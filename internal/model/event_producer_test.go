package model

import (
	"testing"
	"time"
)

func TestEventProducerRoundTrip(t *testing.T) {
	t1 := time.Unix(1_700_000_000, 0).UTC()

	ent := Event{Entity: &EntityEvent{
		EventID:    "ev1",
		ChangeType: EntityCreated,
		Entity:     Entity{ID: "e1", Type: "host"},
		EventTime:  t1,
		RecordedAt: t1,
		Scope:      "scope-x",
		Producer:   "agent-a",
	}}
	rel := Event{Relation: &RelationEvent{
		EventID:    "ev2",
		ChangeType: RelationAdded,
		Relation:   Relation{ID: "r1", Type: "runs_on", From: "e1", To: "e2"},
		EventTime:  t1,
		RecordedAt: t1,
		Scope:      "scope-y",
		Producer:   "agent-b",
	}}

	tests := []struct {
		name  string
		ev    Event
		check func(*testing.T, Event)
	}{
		{
			name: "entity",
			ev:   ent,
			check: func(t *testing.T, got Event) {
				if got.Entity == nil {
					t.Fatal("expected Entity event")
				}
				if got.Entity.Producer != "agent-a" {
					t.Errorf("Producer = %q, want %q", got.Entity.Producer, "agent-a")
				}
				if got.Entity.Scope != "scope-x" {
					t.Errorf("Scope = %q, want %q", got.Entity.Scope, "scope-x")
				}
			},
		},
		{
			name: "relation",
			ev:   rel,
			check: func(t *testing.T, got Event) {
				if got.Relation == nil {
					t.Fatal("expected Relation event")
				}
				if got.Relation.Producer != "agent-b" {
					t.Errorf("Producer = %q, want %q", got.Relation.Producer, "agent-b")
				}
				if got.Relation.Scope != "scope-y" {
					t.Errorf("Scope = %q, want %q", got.Relation.Scope, "scope-y")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EventFromProto(tc.ev.ToProto())
			tc.check(t, got)
		})
	}
}

func TestEventWithoutProducerReadsEmpty(t *testing.T) {
	t1 := time.Unix(1_700_000_000, 0).UTC()

	ev := Event{Entity: &EntityEvent{
		EventID:    "ev-old",
		ChangeType: EntityCreated,
		Entity:     Entity{ID: "e1", Type: "host"},
		EventTime:  t1,
		RecordedAt: t1,
	}}

	got := EventFromProto(ev.ToProto())
	if got.Entity == nil {
		t.Fatal("expected Entity event")
	}
	if got.Entity.Producer != "" {
		t.Errorf("Producer = %q, want empty string", got.Entity.Producer)
	}
}
