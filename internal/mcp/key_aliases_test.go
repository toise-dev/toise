package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func aliasedFixture() (*Server, model.EntityID) {
	g, st := newFixture()
	iface := model.Entity{
		ID:   "01IFACE",
		Type: "network.interface",
		Identity: []model.KeyValue{
			{Key: "host.id", Value: model.StringValue("h1")},
			{Key: "if.index", Value: model.StringValue("1")},
		},
		Attributes: []model.KeyValue{
			{Key: "oper_state", Value: model.StringValue("up")},
			{Key: "speed", Value: model.StringValue("1000")},
		},
	}
	nb := model.Entity{
		ID:       "01NEIGH",
		Type:     "network.neighbor",
		Identity: []model.KeyValue{{Key: "mac", Value: model.StringValue("aa:bb:cc:dd:ee:ff")}},
	}
	g.entities[iface.ID] = iface
	g.entities[nb.ID] = nb
	return New(g, st), nb.ID
}

func attrMap(as []Attribute) map[string]string {
	m := map[string]string{}
	for _, a := range as {
		m[a.Key] = a.Value
	}
	return m
}

func TestGetEntityRendersPublicKeyNames(t *testing.T) {
	s, _ := aliasedFixture()
	_, out, err := s.getEntity(context.Background(), nil, GetEntityInput{EntityID: "01IFACE"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	attrs := attrMap(out.Entity.Attributes)
	if attrs["network.interface.operational_state"] != "up" || attrs["network.interface.bandwidth"] != "1000" {
		t.Errorf("attributes = %v, want the new key names", attrs)
	}
	if _, bad := attrs["oper_state"]; bad {
		t.Errorf("historic key leaked on the read surface: %v", attrs)
	}

	_, nbOut, err := s.getEntity(context.Background(), nil, GetEntityInput{EntityID: "01NEIGH"})
	if err != nil {
		t.Fatalf("getEntity neighbor: %v", err)
	}
	if id := attrMap(nbOut.Entity.Identity); id["toise.mac"] != "aa:bb:cc:dd:ee:ff" || len(id) != 1 {
		t.Errorf("identity = %v, want toise.mac only", id)
	}
	want := model.Entity{Type: "network.neighbor", Identity: []model.KeyValue{{Key: "mac", Value: model.StringValue("aa:bb:cc:dd:ee:ff")}}}.IdentityHash()
	if nbOut.Entity.IdentityFingerprint != want {
		t.Errorf("fingerprint changed by the rename: %s, want %s", nbOut.Entity.IdentityFingerprint, want)
	}
}

func TestFindEntitiesFiltersAcceptBothSpellings(t *testing.T) {
	s, _ := aliasedFixture()
	for _, m := range []map[string]string{
		{"network.interface.operational_state": "up"},
		{"oper_state": "up"},
	} {
		_, out, err := s.findEntities(context.Background(), nil, FindEntitiesInput{Type: "network.interface", Match: m})
		if err != nil {
			t.Fatalf("findEntities %v: %v", m, err)
		}
		if out.Total != 1 {
			t.Errorf("match %v: total = %d, want 1", m, out.Total)
		}
	}
	_, out, _ := s.findEntities(context.Background(), nil, FindEntitiesInput{Type: "network.neighbor", Match: map[string]string{"toise.mac": "aa:bb:cc:dd:ee:ff"}})
	if out.Total != 1 {
		t.Errorf("identity filter on toise.mac: total = %d, want 1", out.Total)
	}
}

func addPod(g *fakeGraph) {
	g.entities["01POD"] = model.Entity{
		ID:       "01POD",
		Type:     "pod",
		Identity: []model.KeyValue{{Key: "k8s.pod.uid", Value: model.StringValue("p1")}},
	}
}

func TestPodTypeRendersPublicAndFiltersAcceptBoth(t *testing.T) {
	g, st := newFixture()
	addPod(g)
	s := New(g, st)
	ctx := context.Background()

	_, got, err := s.getEntity(ctx, nil, GetEntityInput{EntityID: "01POD"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if got.Entity.Type != "k8s.pod" {
		t.Errorf("type = %q, want k8s.pod", got.Entity.Type)
	}
	want := model.Entity{Type: "pod", Identity: []model.KeyValue{{Key: "k8s.pod.uid", Value: model.StringValue("p1")}}}.IdentityHash()
	if got.Entity.IdentityFingerprint != want {
		t.Errorf("fingerprint = %s, want the one computed on the stored type %s", got.Entity.IdentityFingerprint, want)
	}
	for _, typ := range []string{"k8s.pod", "pod"} {
		_, out, err := s.findEntities(ctx, nil, FindEntitiesInput{Type: typ})
		if err != nil {
			t.Fatalf("findEntities %s: %v", typ, err)
		}
		if out.Total != 1 || out.Entities[0].Type != "k8s.pod" {
			t.Errorf("type filter %q: %+v, want the one pod rendered as k8s.pod", typ, out)
		}
	}
}

func TestSameAsRelationRendersPublicAttributeNames(t *testing.T) {
	g, st := newFixture()
	rel := model.Relation{ID: "rel-same", Type: model.RelSameAs, From: "01HOST_WEB", To: "01HOST_DB",
		Attributes: []model.KeyValue{
			{Key: "confidence", Value: model.DoubleValue(0.95)},
			{Key: "basis", Value: model.StringValue("ifPhysAddress")},
		}}
	when := time.Date(2026, 5, 29, 19, 0, 0, 0, time.UTC)
	st.byTime = append(st.byTime, model.Event{Relation: &model.RelationEvent{
		EventID: "rev-same", ChangeType: model.RelationAdded, Relation: rel,
		EventTime: when, RecordedAt: when, SchemaVersion: "1.0",
	}})
	s := New(g, st)
	s.now = func() time.Time { return time.Date(2026, 5, 29, 20, 0, 0, 0, time.UTC) }
	_, out, err := s.recentChanges(context.Background(), nil, RecentChangesInput{Window: "2h"})
	if err != nil {
		t.Fatalf("recentChanges: %v", err)
	}
	var found *Relation
	for i := range out.Changes {
		if r := out.Changes[i].Relation; r != nil && r.Type == model.RelSameAs {
			found = r
		}
	}
	if found == nil {
		t.Fatalf("same_as change not returned: %+v", out.Changes)
	}
	attrs := attrMap(found.Attributes)
	if attrs["toise.relationship.confidence"] == "" || attrs["toise.relationship.basis"] != "ifPhysAddress" {
		t.Errorf("relation attributes = %v, want the toise.relationship.* names", attrs)
	}
	if _, bad := attrs["confidence"]; bad {
		t.Errorf("historic relation key leaked: %v", attrs)
	}
}

func TestRecentChangesListsPublicChangedKeys(t *testing.T) {
	g, st := newFixture()
	iface := g.entities["01HOST_WEB"]
	iface.Type = "network.interface"
	when := time.Date(2026, 5, 29, 19, 0, 0, 0, time.UTC)
	st.byTime = append(st.byTime, model.Event{Entity: &model.EntityEvent{
		EventID: "ev-if", ChangeType: model.EntityStateChanged, Entity: iface,
		EventTime: when, RecordedAt: when, SchemaVersion: "1.0", ChangedKeys: []string{"oper_state"},
	}})
	s := New(g, st)
	s.now = func() time.Time { return time.Date(2026, 5, 29, 20, 0, 0, 0, time.UTC) }
	_, out, err := s.recentChanges(context.Background(), nil, RecentChangesInput{Window: "2h"})
	if err != nil {
		t.Fatalf("recentChanges: %v", err)
	}
	for _, c := range out.Changes {
		if c.EventID != "ev-if" {
			continue
		}
		if len(c.ChangedKeys) != 1 || c.ChangedKeys[0] != "network.interface.operational_state" {
			t.Errorf("changed_keys = %v, want [network.interface.operational_state]", c.ChangedKeys)
		}
		return
	}
	t.Fatal("interface change not returned")
}

func TestDescribeTypeListsPublicKeys(t *testing.T) {
	s, _ := aliasedFixture()
	_, out, err := s.describeType(context.Background(), nil, DescribeTypeInput{Type: "network.interface"})
	if err != nil {
		t.Fatalf("describeType: %v", err)
	}
	have := map[string]bool{}
	for _, k := range out.AttributeKeys {
		have[k.Key] = true
	}
	if !have["network.interface.operational_state"] || have["oper_state"] {
		t.Errorf("attribute keys = %v, want the new name and not oper_state", have)
	}
}
