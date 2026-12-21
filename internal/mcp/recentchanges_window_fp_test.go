package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func TestRecentChangesRelationFingerprintsUsePageEvents(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0).UTC()

	run := func(t *testing.T, deleteBeforeRemove bool, limit int) (RecentChangesOutput, model.Entity, model.Entity) {
		t.Helper()

		host := model.Entity{
			ID:   "h1",
			Type: "host",
			Identity: []model.KeyValue{
				{Key: "host.id", Value: model.StringValue("h1")},
			},
		}
		process := model.Entity{
			ID:   "p1",
			Type: "process",
			Identity: []model.KeyValue{
				{Key: "process.pid", Value: model.StringValue("1")},
			},
		}

		hostCreated := model.Event{Entity: &model.EntityEvent{
			EventID:       "h1-created",
			ChangeType:    model.EntityCreated,
			Entity:        host,
			EventTime:     t0,
			RecordedAt:    t0,
			SchemaVersion: "1.0",
		}}
		processCreated := model.Event{Entity: &model.EntityEvent{
			EventID:       "p1-created",
			ChangeType:    model.EntityCreated,
			Entity:        process,
			EventTime:     t0.Add(time.Second),
			RecordedAt:    t0.Add(time.Second),
			SchemaVersion: "1.0",
		}}
		relationAdded := model.Event{Relation: &model.RelationEvent{
			EventID:    "rel-added",
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:         "rel",
				Type:       "runs_on",
				From:       "p1",
				To:         "h1",
				Structural: true,
			},
			EventTime:     t0.Add(2 * time.Second),
			RecordedAt:    t0.Add(2 * time.Second),
			SchemaVersion: "1.0",
		}}
		relationRemoved := model.Event{Relation: &model.RelationEvent{
			EventID:    "rel-removed",
			ChangeType: model.RelationRemoved,
			Relation: model.Relation{
				ID:         "rel",
				Type:       "runs_on",
				From:       "p1",
				To:         "h1",
				Structural: true,
			},
			EventTime:     t0.Add(3 * time.Second),
			RecordedAt:    t0.Add(3 * time.Second),
			SchemaVersion: "1.0",
		}}
		processDeleted := model.Event{Entity: &model.EntityEvent{
			EventID:       "p1-deleted",
			ChangeType:    model.EntityDeleted,
			Entity:        process,
			EventTime:     t0.Add(4 * time.Second),
			RecordedAt:    t0.Add(4 * time.Second),
			SchemaVersion: "1.0",
		}}

		events := []model.Event{hostCreated, processCreated, relationAdded, relationRemoved, processDeleted}
		if deleteBeforeRemove {
			relationRemoved.Relation.EventTime = t0.Add(4 * time.Second)
			relationRemoved.Relation.RecordedAt = t0.Add(4 * time.Second)
			processDeleted.Entity.EventTime = t0.Add(3 * time.Second)
			processDeleted.Entity.RecordedAt = t0.Add(3 * time.Second)
			events[3], events[4] = events[4], events[3]
		}

		graph := projection.New()
		graph.Apply(hostCreated)

		now := t0.Add(10 * time.Minute)
		st := &fakeStore{byTime: events}
		server := New(graph, st)
		server.now = func() time.Time { return now }

		_, out, err := server.recentChanges(context.Background(), nil, RecentChangesInput{
			From:  t0.Add(-time.Minute).Format(time.RFC3339),
			To:    now.Format(time.RFC3339),
			Limit: limit,
		})
		if err != nil {
			t.Fatalf("recentChanges() error = %v", err)
		}
		return out, process, host
	}

	t.Run("page contains entity events", func(t *testing.T) {
		out, process, host := run(t, false, 0)
		processFingerprint := process.IdentityHash()
		hostFingerprint := host.IdentityHash()

		relationCount := 0
		for _, change := range out.Changes {
			if change.Relation == nil {
				continue
			}
			relationCount++
			if got := change.Relation.FromFingerprint; got != processFingerprint {
				t.Errorf("FromFingerprint = %q, want %q", got, processFingerprint)
			}
			if got := change.Relation.ToFingerprint; got != hostFingerprint {
				t.Errorf("ToFingerprint = %q, want %q", got, hostFingerprint)
			}
		}
		if relationCount != 2 {
			t.Fatalf("relation change count = %d, want 2", relationCount)
		}
	})

	t.Run("page excludes entity events", func(t *testing.T) {
		out, _, host := run(t, true, 1)
		if len(out.Changes) != 1 {
			t.Fatalf("len(out.Changes) = %d, want 1", len(out.Changes))
		}
		relation := out.Changes[0].Relation
		if relation == nil {
			t.Fatal("the only page change is not a relation")
		}
		if relation.FromFingerprint != "" {
			t.Errorf("FromFingerprint = %q, want empty", relation.FromFingerprint)
		}
		if got, want := relation.ToFingerprint, host.IdentityHash(); got != want {
			t.Errorf("ToFingerprint = %q, want graph fallback %q", got, want)
		}
	})
}
