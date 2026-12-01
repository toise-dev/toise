package ingest

import (
	"context"
	"testing"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/toise-dev/toise/internal/canonical"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

func sendEntity(t *testing.T, ent string, ident, attrs map[string]string) (*projection.Graph, *store.Store, func(map[string]string, map[string]string)) {
	t.Helper()
	client, g, st := startReceiver(t)
	send := func(id, at map[string]string) {
		ld := plog.NewLogs()
		sl := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
		entityRecord(sl, evEntityState, ent, id, at)
		export(t, client, ld)
	}
	send(ident, attrs)
	return g, st, send
}

func TestIngestAliasedIdentityKeyResolvesToOneEntity(t *testing.T) {
	cases := []struct {
		name, entType, newKey, oldKey string
	}{
		{"neighbor mac", "network.neighbor", "toise.mac", "mac"},
		{"vm id", "compute.vm", "toise.vmid", "vmid"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, _, send := sendEntity(t, c.entType, map[string]string{c.newKey: "v1"}, nil)
			send(map[string]string{c.oldKey: "v1"}, nil)

			ents := g.ListEntities(c.entType)
			if len(ents) != 1 {
				t.Fatalf("%d entities, want 1: both spellings name the same entity", len(ents))
			}
			if got := ents[0].Identity[0].Key; got != c.oldKey {
				t.Errorf("stored identity key = %q, want the historic %q", got, c.oldKey)
			}
			want := model.Entity{Type: c.entType, Identity: []model.KeyValue{{Key: c.oldKey, Value: model.StringValue("v1")}}}.IdentityHash()
			if got := ents[0].IdentityHash(); got != want {
				t.Errorf("fingerprint = %s, want the historic-spelling fingerprint %s", got, want)
			}
		})
	}
}

func TestIngestAliasedAttributeIsStoredHistoric(t *testing.T) {
	g, _, _ := sendEntity(t, "network.interface", map[string]string{"host.id": "h1", "if.index": "1"},
		map[string]string{"network.interface.operational_state": "up", "network.interface.mtu": "1500"})
	ents := g.ListEntities("network.interface")
	if len(ents) != 1 {
		t.Fatalf("%d interfaces, want 1", len(ents))
	}
	got := map[string]string{}
	for _, kv := range ents[0].Attributes {
		got[kv.Key] = kv.Value.Str()
	}
	if got["oper_state"] != "up" || got["mtu"] != "1500" {
		t.Errorf("attributes = %v, want oper_state and mtu under the historic keys", got)
	}
	if _, bad := got["network.interface.operational_state"]; bad {
		t.Errorf("new spelling leaked into storage: %v", got)
	}
}

func TestIngestNewStateKeyClassifiesAsStateChange(t *testing.T) {
	ident := map[string]string{"host.id": "h1", "if.index": "1"}
	_, st, send := sendEntity(t, "network.interface", ident, map[string]string{"network.interface.operational_state": "up"})
	send(ident, map[string]string{"network.interface.operational_state": "down"})

	ents, err := st.ReadByTimeRange(context.Background(), t0.Add(-1), t0.Add(1))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var last *model.EntityEvent
	for i := range ents {
		if ents[i].Entity != nil {
			last = ents[i].Entity
		}
	}
	if last == nil || last.ChangeType != model.EntityStateChanged {
		t.Fatalf("last change = %+v, want entity.state_changed as oper_state up->down does today", last)
	}
}

func TestIngestPublicTypeNameResolvesToTheStoredEntity(t *testing.T) {
	ident := map[string]string{"k8s.pod.uid": "p1"}
	client, g, _ := startReceiver(t)
	for i, typ := range []string{"pod", "k8s.pod"} {
		ld := plog.NewLogs()
		entityRecord(ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty(), evEntityState, typ, ident,
			map[string]string{"k8s.pod.phase": []string{"Pending", "Running"}[i]})
		export(t, client, ld)
	}

	ents := g.ListEntities("pod")
	if len(ents) != 1 {
		t.Fatalf("%d pods stored, want 1", len(ents))
	}
	if n := len(g.ListEntities("k8s.pod")); n != 0 {
		t.Errorf("%d entities stored under the public type name, want 0", n)
	}
	if len(ents[0].Attributes) != 1 || ents[0].Attributes[0].Value.Str() != "Running" {
		t.Errorf("attributes = %+v, want the k8s.pod record accepted and applied to the stored pod", ents[0].Attributes)
	}
	want := model.Entity{Type: "pod", Identity: []model.KeyValue{{Key: "k8s.pod.uid", Value: model.StringValue("p1")}}}.IdentityHash()
	if got := ents[0].IdentityHash(); got != want {
		t.Errorf("fingerprint = %s, want %s", got, want)
	}
}

func sameAsRecord(confKey, basisKey string) plog.LogRecord {
	lr := embeddedRecord("network.device", map[string]string{"name": "sw1"}, []relDesc{{
		relType: model.RelSameAs, toType: "network.device", toID: map[string]string{"mac": "00:11:22:33:44:55"},
	}})
	rels, _ := lr.Attributes().Get(attrEntityRelationships)
	m := rels.Slice().At(0).Map()
	m.PutDouble(confKey, 0.95)
	m.PutStr(basisKey, "ifPhysAddress")
	return lr
}

func TestIngestSameAsNewRelationKeysBehaveLikeHistoric(t *testing.T) {
	for _, keys := range [][2]string{
		{"confidence", "basis"},
		{"toise.relationship.confidence", "toise.relationship.basis"},
	} {
		f := &fakeEngine{}
		if _, _, err := newEmbeddedReconciler().handle(f, sameAsRecord(keys[0], keys[1]), "", ""); err != nil {
			t.Fatalf("%v: %v", keys, err)
		}
		if f.relAdds != 1 {
			t.Fatalf("%v: %d relations added, want 1 (belief must not be dropped as inert)", keys, f.relAdds)
		}
		rel := model.Relation{Type: model.RelSameAs, Attributes: f.lastRelation.Attributes}
		if c, ok := canonical.Confidence(rel); !ok || c < 0.9 {
			t.Errorf("%v: stored confidence = %v ok=%v, want >= 0.9 under the historic key", keys, c, ok)
		}
		stored := map[string]bool{}
		for _, kv := range f.lastRelation.Attributes {
			stored[kv.Key] = true
		}
		if !stored["confidence"] || !stored["basis"] || len(stored) != 2 {
			t.Errorf("%v: stored relation keys = %v, want exactly confidence and basis", keys, stored)
		}
	}
}
