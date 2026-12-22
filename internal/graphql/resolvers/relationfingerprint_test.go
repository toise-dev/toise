package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

func fpEntity(id, typ, key string) model.Entity {
	return model.Entity{ID: model.EntityID(id), Type: typ, Identity: []model.KeyValue{{Key: key, Value: model.StringValue(id)}}}
}

func fpCreate(e model.Entity) model.Event {
	return model.Event{Entity: &model.EntityEvent{EventID: "c-" + string(e.ID), ChangeType: model.EntityCreated, Entity: e, EventTime: testT0.Add(-time.Hour)}}
}

func fpRunsOn(from, to string, ct model.ChangeType) model.Event {
	return model.Event{Relation: &model.RelationEvent{
		EventID: "r-" + from + "-" + ct.String(), ChangeType: ct, EventTime: testT0.Add(-time.Hour),
		Relation: model.Relation{ID: model.ComputeRelationID("runs_on", model.EntityID(from), model.EntityID(to)), Type: "runs_on", From: model.EntityID(from), To: model.EntityID(to)},
	}}
}

func relationsOf(t *testing.T, g *projection.Graph) []string {
	t.Helper()
	first := 10
	conn, err := newReplicaResolver(g, &fakeEventReader{journal: hexJournal(0x44)}, time.Now()).Relations(context.Background(), nil, &first, nil, nil)
	if err != nil {
		t.Fatalf("Relations: %v", err)
	}
	if len(conn.Edges) != 1 {
		t.Fatalf("got %d edges, want 1", len(conn.Edges))
	}
	n := conn.Edges[0].Node
	deref := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		if *p == "" {
			t.Fatal("a fingerprint is never the empty string")
		}
		return *p
	}
	return []string{deref(n.FromFingerprint), deref(n.ToFingerprint)}
}

func TestRelationsCarryEndpointFingerprints(t *testing.T) {
	proc, host := fpEntity("p1", "process", "process.pid"), fpEntity("h1", "host", "host.id")
	g := projection.New()
	g.Apply(fpCreate(proc))
	g.Apply(fpCreate(host))
	g.Apply(fpRunsOn("p1", "h1", model.RelationAdded))

	got := relationsOf(t, g)
	if got[0] != proc.IdentityHash() || got[1] != host.IdentityHash() {
		t.Fatalf("fingerprints = %v, want [%s %s]", got, proc.IdentityHash(), host.IdentityHash())
	}
}

func TestRelationsUnknownEndpointIsNull(t *testing.T) {
	host := fpEntity("h1", "host", "host.id")
	g := projection.New()
	g.Apply(fpCreate(host))
	g.Apply(fpRunsOn("p1", "h1", model.RelationAdded))

	got := relationsOf(t, g)
	if got[0] != "<nil>" || got[1] != host.IdentityHash() {
		t.Fatalf("fingerprints = %v, want [<nil> %s]", got, host.IdentityHash())
	}
}

func TestRelationsSoftDeletedEndpointResolves(t *testing.T) {
	proc, host := fpEntity("p1", "process", "process.pid"), fpEntity("h1", "host", "host.id")
	g := projection.New()
	g.Apply(fpCreate(proc))
	g.Apply(fpCreate(host))
	g.Apply(fpRunsOn("p1", "h1", model.RelationAdded))
	g.Apply(model.Event{Entity: &model.EntityEvent{EventID: "d-h1", ChangeType: model.EntityDeleted, Entity: host}})
	if _, found, deleted := g.GetEntity("h1"); !found || !deleted {
		t.Fatalf("fixture: h1 found=%v deleted=%v, want a tombstone", found, deleted)
	}
	g.Apply(fpRunsOn("p1", "h1", model.RelationAdded))

	got := relationsOf(t, g)
	if got[1] != host.IdentityHash() {
		t.Fatalf("to fingerprint = %s, want the tombstone's %s", got[1], host.IdentityHash())
	}
}

func TestGraphFingerprintsNilGraph(t *testing.T) {
	if got := graphFingerprints(nil)("h1"); got != nil {
		t.Fatalf("graphFingerprints(nil) = %q, want nil", *got)
	}
}

// An endpoint created and deleted inside the window is unknown to the graph
// that answers; the removed relation must still name it.
func TestGraphDiffNamesEndpointGoneInWindow(t *testing.T) {
	proc, host := fpEntity("p1", "process", "process.pid"), fpEntity("h1", "host", "host.id")
	evs := []model.Event{
		fpCreate(proc),
		fpRunsOn("p1", "h1", model.RelationAdded),
		{Entity: &model.EntityEvent{EventID: "d-p1", ChangeType: model.EntityDeleted, Entity: proc, EventTime: testT0.Add(-time.Hour)}},
		fpRunsOn("p1", "h1", model.RelationRemoved),
	}
	f := &fakeEventReader{events: map[uint64]model.Event{}}
	for i := len(evs) - 1; i >= 0; i-- { // entries are stored newest-first
		seq := uint64(i + 1)
		f.events[seq] = evs[i]
		f.entries = append(f.entries, store.TimeIndexEntry{Seq: seq})
	}

	live := projection.New()
	live.Apply(fpCreate(host))
	for _, tc := range []struct {
		name   string
		graph  Graph
		wantTo string
	}{
		{"no live graph", nil, "<nil>"},
		{"live graph knows the host", live, host.IdentityHash()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestResolver(f)
			r.Graph = tc.graph
			to := testTo
			d, err := r.GraphDiff(testCtx, testFrom, &to, nil, nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("GraphDiff: %v", err)
			}
			rels := append(append(d.RelationsTransient, d.RelationsRemoved...), d.RelationsAdded...)
			if len(rels) != 1 {
				t.Fatalf("got %d relations in the diff, want 1: %+v", len(rels), d.Totals)
			}
			rel := rels[0]
			if rel.FromFingerprint == nil || *rel.FromFingerprint != proc.IdentityHash() {
				t.Errorf("from fingerprint = %v, want %s from the window", rel.FromFingerprint, proc.IdentityHash())
			}
			gotTo := "<nil>"
			if rel.ToFingerprint != nil {
				gotTo = *rel.ToFingerprint
			}
			if gotTo != tc.wantTo {
				t.Errorf("to fingerprint = %s, want %s", gotTo, tc.wantTo)
			}
		})
	}
}
