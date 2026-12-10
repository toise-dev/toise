package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func TestRelationOutCarriesFingerprints(t *testing.T) {
	host := model.Entity{ID: "h1", Type: "host", Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("h1")}}}
	gone := model.Entity{ID: "p1", Type: "process", Identity: []model.KeyValue{{Key: "process.pid", Value: model.StringValue("1")}}}
	window := []model.Event{{Entity: &model.EntityEvent{EventID: "d", ChangeType: model.EntityDeleted, Entity: gone}}}
	live := func(id model.EntityID) string {
		if id == host.ID {
			return host.IdentityHash()
		}
		return ""
	}
	fp := windowFingerprintLookup(window, live)

	rel := relationOut(model.Relation{ID: "r", Type: "runs_on", From: "p1", To: "h1"}, fp)
	if rel.FromFingerprint != gone.IdentityHash() || rel.ToFingerprint != host.IdentityHash() {
		t.Fatalf("fingerprints = %q %q, want %q %q", rel.FromFingerprint, rel.ToFingerprint, gone.IdentityHash(), host.IdentityHash())
	}

	unknown := relationOut(model.Relation{ID: "r2", Type: "runs_on", From: "x", To: "h1"}, fp)
	b, err := json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"from_fingerprint"`) || !strings.Contains(string(b), `"to_fingerprint":"`+host.IdentityHash()+`"`) {
		t.Fatalf("an unknown endpoint must omit its fingerprint, a known one carry it: %s", b)
	}
	if graphFingerprintLookup(nil)("h1") != "" {
		t.Fatal("graphFingerprintLookup(nil) must resolve nothing")
	}
}

// Change events resolve against the live graph, tombstones included: a
// relation event whose endpoint has since been deleted still names it.
func TestGraphFingerprintLookupReadsTombstones(t *testing.T) {
	host := model.Entity{ID: "h1", Type: "host", Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("h1")}}}
	g := projection.New()
	g.Apply(model.Event{Entity: &model.EntityEvent{EventID: "c", ChangeType: model.EntityCreated, Entity: host}})
	g.Apply(model.Event{Entity: &model.EntityEvent{EventID: "d", ChangeType: model.EntityDeleted, Entity: host}})
	if _, found, deleted := g.GetEntity("h1"); !found || !deleted {
		t.Fatalf("fixture: found=%v deleted=%v, want a tombstone", found, deleted)
	}
	ch := changeOut(model.Event{Relation: &model.RelationEvent{
		EventID: "r", ChangeType: model.RelationRemoved,
		Relation: model.Relation{ID: "r", Type: "runs_on", From: "p1", To: "h1"},
	}}, graphFingerprintLookup(g))
	if ch.Relation == nil || ch.Relation.ToFingerprint != host.IdentityHash() || ch.Relation.FromFingerprint != "" {
		t.Fatalf("relation = %+v, want to_fingerprint %q from the tombstone and no from_fingerprint", ch.Relation, host.IdentityHash())
	}
}
