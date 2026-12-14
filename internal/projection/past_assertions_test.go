package projection

import (
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func applyEntityEvent(g *Graph, ct model.ChangeType, id string, t time.Time, producer, scope string) {
	g.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: ct,
		Entity:     model.Entity{ID: model.EntityID(id), Type: "host"},
		EventTime:  t,
		RecordedAt: t,
		Producer:   producer,
		Scope:      scope,
	}})
}

func applyRelationEvent(g *Graph, ct model.ChangeType, id string, t time.Time, producer, scope string) {
	g.Apply(model.Event{Relation: &model.RelationEvent{
		ChangeType: ct,
		Relation:   model.Relation{ID: model.RelationID(id), Type: "runs_on", From: "e1", To: "e2"},
		EventTime:  t,
		RecordedAt: t,
		Producer:   producer,
		Scope:      scope,
	}})
}

func TestPastAssertionNamesRecentProducers(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "agent-a", "scope-x")
	applyEntityEvent(g, model.EntityAttributeUpdated, "e1", base.Add(5*time.Minute), "agent-b", "scope-y")

	pa, ok := g.PastAssertingProducers("e1", base.Add(10*time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-a", "agent-b"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
	if want := []string{"scope-x", "scope-y"}; !reflect.DeepEqual(pa.Scopes, want) {
		t.Errorf("Scopes = %v, want %v", pa.Scopes, want)
	}
	if pa.Unattributed != 0 {
		t.Errorf("Unattributed = %d, want 0", pa.Unattributed)
	}
}

func TestPastAssertionDropsSilentProducer(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "agent-a", "scope-x")
	applyEntityEvent(g, model.EntityAttributeUpdated, "e1", base.Add(20*time.Minute), "agent-b", "scope-y")

	pa, ok := g.PastAssertingProducers("e1", base.Add(20*time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-b"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
}

func TestPastAssertionIgnoresLaterEvents(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "agent-a", "scope-x")
	applyEntityEvent(g, model.EntityAttributeUpdated, "e1", base.Add(10*time.Minute), "agent-b", "scope-y")

	pa, ok := g.PastAssertingProducers("e1", base.Add(5*time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-a"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
}

func TestPastAssertionClearedByDelete(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "agent-a", "scope-x")
	applyEntityEvent(g, model.EntityDeleted, "e1", base.Add(time.Minute), "agent-a", "scope-x")
	applyEntityEvent(g, model.EntityCreated, "e1", base.Add(2*time.Minute), "agent-b", "scope-y")

	pa, ok := g.PastAssertingProducers("e1", base.Add(3*time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-b"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
}

func TestPastAssertionCountsUnattributed(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "", "scope-x")
	applyEntityEvent(g, model.EntityAttributeUpdated, "e1", base, "agent-a", "scope-x")

	pa, ok := g.PastAssertingProducers("e1", base.Add(time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-a"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
	if pa.Unattributed != 1 {
		t.Errorf("Unattributed = %d, want 1", pa.Unattributed)
	}
}

func TestPastRelationAssertion(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	g.past.enable()
	applyRelationEvent(g, model.RelationAdded, "r1", base, "agent-a", "scope-x")
	applyRelationEvent(g, model.RelationRemoved, "r1", base.Add(time.Minute), "agent-a", "scope-x")
	applyRelationEvent(g, model.RelationAdded, "r1", base.Add(2*time.Minute), "agent-c", "scope-z")

	pa, ok := g.PastRelationAssertingProducers("r1", base.Add(3*time.Minute))
	if !ok {
		t.Fatal("expected tracking to be enabled")
	}
	if want := []string{"agent-c"}; !reflect.DeepEqual(pa.Producers, want) {
		t.Errorf("Producers = %v, want %v", pa.Producers, want)
	}
}

func TestLiveGraphDoesNotTrackPastAssertions(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	g := New()
	applyEntityEvent(g, model.EntityCreated, "e1", base, "agent-a", "scope-x")

	if _, ok := g.PastAssertingProducers("e1", base); ok {
		t.Errorf("PastAssertingProducers ok = true, want false on live graph")
	}
}
