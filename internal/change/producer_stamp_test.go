package change

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func TestObservedEventsCarryTheirProducer(t *testing.T) {
	now := t0
	e, _ := refcountEngine(t, &now)

	obs := EntityObservation{
		Type:      "host",
		Identity:  []model.KeyValue{kv("id", "h9")},
		Producer:  "agent-a",
		Interval:  time.Hour,
		EventTime: now,
	}
	ev, err := e.ObserveEntity(obs)
	if err != nil {
		t.Fatalf("ObserveEntity: %v", err)
	}
	if ev.Entity == nil {
		t.Fatalf("expected entity event, got %+v", ev)
	}
	if got := ev.Entity.Producer; got != "agent-a" {
		t.Fatalf("Producer = %q, want %q", got, "agent-a")
	}

	obs.Producer = "agent-b"
	ev, err = e.ObserveEntity(obs)
	if err != nil {
		t.Fatalf("ObserveEntity (agent-b): %v", err)
	}
	if ev.Entity == nil {
		t.Fatalf("expected entity event from agent-b, got %+v", ev)
	}
	if got := ev.Entity.Producer; got != "agent-b" {
		t.Fatalf("Producer = %q, want %q", got, "agent-b")
	}
}

func TestProducerDeleteCarriesTheProducer(t *testing.T) {
	now := t0
	e, _ := refcountEngine(t, &now)

	obs := EntityObservation{
		Type:      "host",
		Identity:  []model.KeyValue{kv("id", "h9")},
		Producer:  "agent-a",
		Interval:  time.Hour,
		EventTime: now,
	}
	if _, err := e.ObserveEntity(obs); err != nil {
		t.Fatalf("ObserveEntity: %v", err)
	}

	ev, emitted, err := e.DeleteEntity(obs)
	if err != nil {
		t.Fatalf("DeleteEntity: %v", err)
	}
	if !emitted {
		t.Fatalf("expected delete to emit an event")
	}
	if ev.Entity == nil {
		t.Fatalf("expected entity event, got %+v", ev)
	}
	if got := ev.Entity.Producer; got != "agent-a" {
		t.Fatalf("Producer = %q, want %q", got, "agent-a")
	}
	if got := ev.Entity.DeleteSource; got != model.DeleteSourceProducer {
		t.Fatalf("DeleteSource = %v, want %v", got, model.DeleteSourceProducer)
	}
}

func TestRelationEventsCarryTheirProducer(t *testing.T) {
	now := t0
	e, _ := refcountEngine(t, &now)
	from, to := bothEnds(t, e, now, time.Hour)

	rel := RelationObservation{
		Type:      model.RelBoundTo,
		From:      from,
		To:        to,
		Producer:  "pA",
		Interval:  time.Hour,
		EventTime: now,
	}
	ev, emitted, err := e.ObserveRelation(rel)
	if err != nil {
		t.Fatalf("ObserveRelation (pA): %v", err)
	}
	if !emitted {
		t.Fatalf("expected relation observation by pA to emit")
	}
	if ev.Relation == nil {
		t.Fatalf("expected relation event, got %+v", ev)
	}
	if got := ev.Relation.Producer; got != "pA" {
		t.Fatalf("Producer = %q, want %q", got, "pA")
	}

	rel.Producer = "pB"
	if _, _, err := e.ObserveRelation(rel); err != nil {
		t.Fatalf("ObserveRelation (pB): %v", err)
	}

	rel.Producer = "pA"
	if _, _, err := e.RemoveRelation(rel); err != nil {
		t.Fatalf("RemoveRelation (pA): %v", err)
	}

	rel.Producer = "pB"
	ev, emitted, err = e.RemoveRelation(rel)
	if err != nil {
		t.Fatalf("RemoveRelation (pB): %v", err)
	}
	if !emitted {
		t.Fatalf("expected second removal to emit")
	}
	if ev.Relation == nil {
		t.Fatalf("expected relation event, got %+v", ev)
	}
	if got := ev.Relation.Producer; got != "pB" {
		t.Fatalf("Producer = %q, want %q", got, "pB")
	}
	if got := ev.Relation.DeleteSource; got != model.DeleteSourceProducer {
		t.Fatalf("DeleteSource = %v, want %v", got, model.DeleteSourceProducer)
	}
}

func TestLivenessExpiryNamesTheSilentProducer(t *testing.T) {
	now := t0
	e, _ := refcountEngine(t, &now)

	if _, err := e.ObserveEntity(EntityObservation{
		Type:      "host",
		Identity:  []model.KeyValue{kv("id", "h7")},
		Producer:  "agent-s",
		Interval:  time.Minute,
		EventTime: now,
	}); err != nil {
		t.Fatalf("ObserveEntity: %v", err)
	}

	var events []model.Event
	unsub := e.Subscribe(func(ev model.Event, hp bool) {
		events = append(events, ev)
	})
	defer unsub()

	now = now.Add(10 * time.Minute)
	if _, err := e.Sweep(); err != nil {
		t.Fatalf("Sweep: %v", err)
	}

	for _, ev := range events {
		if ev.Entity == nil {
			continue
		}
		if ev.Entity.ChangeType != model.EntityDeleted {
			continue
		}
		if ev.Entity.DeleteSource != model.DeleteSourceLivenessExpiry {
			continue
		}
		if got := ev.Entity.Producer; got != "agent-s" {
			t.Fatalf("liveness expiry Producer = %q, want %q", got, "agent-s")
		}
		return
	}
	t.Fatalf("no liveness-expiry entity delete event found among %d events", len(events))
}

func TestCascadeRemovalNamesNobody(t *testing.T) {
	now := t0
	e, _ := refcountEngine(t, &now)

	hostObs := EntityObservation{
		Type:      "host",
		Identity:  []model.KeyValue{kv("id", "h5")},
		Producer:  "agent-c",
		EventTime: now,
	}
	addrObs := EntityObservation{
		Type:      "network.address",
		Identity:  []model.KeyValue{kv("address", "10.0.0.5")},
		Producer:  "agent-c",
		EventTime: now,
	}
	if _, err := e.ObserveEntity(hostObs); err != nil {
		t.Fatalf("ObserveEntity host: %v", err)
	}
	if _, err := e.ObserveEntity(addrObs); err != nil {
		t.Fatalf("ObserveEntity address: %v", err)
	}

	from := EndpointRef{Type: "host", Identity: []model.KeyValue{kv("id", "h5")}}
	to := EndpointRef{Type: "network.address", Identity: []model.KeyValue{kv("address", "10.0.0.5")}}
	if _, _, err := e.ObserveRelation(RelationObservation{
		Type:      model.RelBoundTo,
		From:      from,
		To:        to,
		Producer:  "agent-c",
		EventTime: now,
	}); err != nil {
		t.Fatalf("ObserveRelation: %v", err)
	}

	var events []model.Event
	unsub := e.Subscribe(func(ev model.Event, hp bool) {
		events = append(events, ev)
	})
	defer unsub()

	if _, _, err := e.DeleteEntity(hostObs); err != nil {
		t.Fatalf("DeleteEntity host: %v", err)
	}

	for _, ev := range events {
		if ev.Relation == nil {
			continue
		}
		if ev.Relation.ChangeType != model.RelationRemoved {
			continue
		}
		if ev.Relation.DeleteSource != model.DeleteSourceCascade {
			continue
		}
		if got := ev.Relation.Producer; got != "" {
			t.Fatalf("cascade removal Producer = %q, want empty", got)
		}
		return
	}
	t.Fatalf("no cascade relation removal event found among %d events", len(events))
}