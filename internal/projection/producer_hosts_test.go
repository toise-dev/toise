package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

type producerHostsTestJournal struct {
	events []model.Event
}

func (j *producerHostsTestJournal) add(at time.Time, event model.Event) {
	switch {
	case event.Entity != nil:
		event.Entity.EventTime = at
		event.Entity.RecordedAt = at
	case event.Relation != nil:
		event.Relation.EventTime = at
		event.Relation.RecordedAt = at
	}
	j.events = append(j.events, event)
}

func producerHostsTestEntityEvent(entityID, entityType, identityKey, identityValue, producer string, changeType model.ChangeType) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		ChangeType: changeType,
		Entity: model.Entity{
			ID:   model.EntityID(entityID),
			Type: entityType,
			Identity: []model.KeyValue{{
				Key:   identityKey,
				Value: model.StringValue(identityValue),
			}},
		},
		Producer: producer,
	}}
}

func producerHostsTestInstance(entityID, instanceID, producer string, changeType model.ChangeType) model.Event {
	return producerHostsTestEntityEvent(
		entityID,
		model.TypeServiceInstance,
		"service.instance.id",
		instanceID,
		producer,
		changeType,
	)
}

func producerHostsTestHost(entityID, hostID, producer string, changeType model.ChangeType) model.Event {
	return producerHostsTestEntityEvent(
		entityID,
		model.TypeHost,
		"host.id",
		hostID,
		producer,
		changeType,
	)
}

func producerHostsTestRunsOn(relationID, fromEntityID, toEntityID, producer string) model.Event {
	return model.Event{Relation: &model.RelationEvent{
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID:   model.RelationID(relationID),
			Type: model.RelRunsOn,
			From: model.EntityID(fromEntityID),
			To:   model.EntityID(toEntityID),
		},
		Producer: producer,
	}}
}

func producerHostsTestCloneJournal() []model.Event {
	var journal producerHostsTestJournal

	journal.add(t0, producerHostsTestInstance("entity-a5", "a5", "a5", model.EntityCreated))
	journal.add(t0.Add(1*time.Minute), producerHostsTestInstance("entity-a1", "a1", "", model.EntityCreated))
	journal.add(t0.Add(2*time.Minute), producerHostsTestInstance("entity-a2", "a2", "", model.EntityCreated))
	journal.add(t0.Add(3*time.Minute), producerHostsTestInstance("entity-a3", "a3", "", model.EntityCreated))
	journal.add(t0.Add(4*time.Minute), producerHostsTestInstance("entity-a4", "a4", "", model.EntityCreated))
	journal.add(t0.Add(5*time.Minute), producerHostsTestInstance("entity-h1", "h1", "", model.EntityCreated))

	journal.add(t0.Add(6*time.Minute), producerHostsTestHost("entity-h-clone", "h-clone", "", model.EntityCreated))
	journal.add(t0.Add(7*time.Minute), producerHostsTestHost("entity-h-3", "h-3", "", model.EntityCreated))
	journal.add(t0.Add(8*time.Minute), producerHostsTestHost("entity-h-hyp", "h-hyp", "", model.EntityCreated))

	journal.add(t0.Add(9*time.Minute), producerHostsTestRunsOn("relation-a1", "entity-a1", "entity-h-clone", "a1"))
	journal.add(t0.Add(10*time.Minute), producerHostsTestRunsOn("relation-a2", "entity-a2", "entity-h-clone", "a2"))
	journal.add(t0.Add(11*time.Minute), producerHostsTestRunsOn("relation-a3", "entity-a3", "entity-h-3", "a3"))
	journal.add(t0.Add(12*time.Minute), producerHostsTestRunsOn("relation-h1", "entity-h1", "entity-h-hyp", "h1"))

	journal.add(t0.Add(31*time.Minute), producerHostsTestInstance("entity-a1", "a1", "a1", model.EntityUnchanged))
	journal.add(t0.Add(32*time.Minute), producerHostsTestInstance("entity-a2", "a2", "a2", model.EntityUnchanged))
	journal.add(t0.Add(33*time.Minute), producerHostsTestInstance("entity-a3", "a3", "a3", model.EntityUnchanged))
	journal.add(t0.Add(34*time.Minute), producerHostsTestInstance("entity-a4", "a4", "a4", model.EntityUnchanged))
	journal.add(t0.Add(35*time.Minute), producerHostsTestInstance("entity-h1", "h1", "h1", model.EntityUnchanged))
	journal.add(t0.Add(36*time.Minute), producerHostsTestHost("entity-h-clone", "h-clone", "h1", model.EntityUnchanged))
	journal.add(t0.Add(40*time.Minute), producerHostsTestInstance("entity-ghost", "ghost", "", model.EntityCreated))

	return journal.events
}

func applyProducerHostsTestJournal(g *Graph, events []model.Event) {
	for _, event := range events {
		g.Apply(event)
	}
}

func TestProducerHostClaimsTwoReplicasSameJournal(t *testing.T) {
	journal := producerHostsTestCloneJournal()
	first := New()
	second := New()
	applyProducerHostsTestJournal(first, journal)
	applyProducerHostsTestJournal(second, journal)

	firstClaims := first.ProducerHostClaims()
	secondClaims := second.ProducerHostClaims()
	if !reflect.DeepEqual(firstClaims, secondClaims) {
		t.Fatalf("replica claims differ:\nfirst:  %#v\nsecond: %#v", firstClaims, secondClaims)
	}

	want := ProducerHostClaims{
		SharedHost: map[string][]string{
			"h-clone": {"a1", "a2"},
		},
		SharedInstance: map[string][]string{},
		Indeterminate:  []string{"a4"},
		Heard:          5,
		Unattributed:   1,
		Newest:         t0.Add(36 * time.Minute),
		Complete:       true,
		Truncated:      false,
	}
	if !reflect.DeepEqual(firstClaims, want) {
		t.Fatalf("unexpected claims:\ngot:  %#v\nwant: %#v", firstClaims, want)
	}
}

type producerHostsTestReader struct {
	events  []model.Event
	horizon time.Time
}

func (r producerHostsTestReader) NewestEventTime() (time.Time, bool, error) {
	var newest time.Time
	ok := false
	for _, event := range r.events {
		at := producerHostsTestEventTime(event)
		if !ok || at.After(newest) {
			newest = at
			ok = true
		}
	}
	return newest, ok, nil
}

func (r producerHostsTestReader) PruneHorizon() time.Time {
	return r.horizon
}

func (r producerHostsTestReader) ScanByTimeRange(_ context.Context, start, end time.Time, fn func(model.Event) error) error {
	for _, event := range r.events {
		at := producerHostsTestEventTime(event)
		if at.Before(start) || at.After(end) {
			continue
		}
		if err := fn(event); err != nil {
			return err
		}
	}
	return nil
}

func producerHostsTestEventTime(event model.Event) time.Time {
	switch {
	case event.Entity != nil:
		return event.Entity.EventTime
	case event.Relation != nil:
		return event.Relation.EventTime
	default:
		return time.Time{}
	}
}

func TestProducerHostClaimsSurviveSnapshotRestart(t *testing.T) {
	ctx := context.Background()
	journal := producerHostsTestCloneJournal()
	first := New()
	applyProducerHostsTestJournal(first, journal)
	want := first.ProducerHostClaims()

	snapshot := first.SnapshotEvents(t0.Add(2 * time.Hour))
	second := New()
	applyProducerHostsTestJournal(second, snapshot)
	if got := second.ProducerHostClaims(); len(got.SharedHost) != 0 {
		t.Fatalf("claims unexpectedly survived without warm: %#v", got.SharedHost)
	}

	reader := producerHostsTestReader{events: journal}
	if err := second.WarmProducerWindow(ctx, reader); err != nil {
		t.Fatalf("warm producer window: %v", err)
	}
	if got := second.ProducerHostClaims(); !reflect.DeepEqual(got, want) {
		t.Fatalf("warmed claims differ:\ngot:  %#v\nwant: %#v", got, want)
	}
	if !second.ProducerHostClaims().Complete {
		t.Fatal("zero prune horizon must leave the window complete")
	}

	newest, ok, err := reader.NewestEventTime()
	if err != nil || !ok {
		t.Fatalf("read test journal newest: ok=%v err=%v", ok, err)
	}
	pruned := New()
	applyProducerHostsTestJournal(pruned, snapshot)
	prunedReader := producerHostsTestReader{
		events:  journal,
		horizon: newest.Add(-ProducerWindow + time.Nanosecond),
	}
	if err := pruned.WarmProducerWindow(ctx, prunedReader); err != nil {
		t.Fatalf("warm pruned producer window: %v", err)
	}
	if pruned.ProducerHostClaims().Complete {
		t.Fatal("prune horizon after window start must mark the window incomplete")
	}

	empty := New()
	if err := empty.WarmProducerWindow(ctx, producerHostsTestReader{}); err != nil {
		t.Fatalf("warm empty journal: %v", err)
	}
	if !empty.ProducerHostClaims().Complete {
		t.Fatal("empty journal must leave the window complete")
	}
}

func TestProducerHostClaimsSharedInstance(t *testing.T) {
	var journal producerHostsTestJournal
	journal.add(t0, producerHostsTestInstance("entity-p", "p", "", model.EntityCreated))
	journal.add(t0.Add(1*time.Minute), producerHostsTestHost("entity-h-b", "h-b", "", model.EntityCreated))
	journal.add(t0.Add(2*time.Minute), producerHostsTestHost("entity-h-a", "h-a", "", model.EntityCreated))
	journal.add(t0.Add(3*time.Minute), producerHostsTestRunsOn("relation-p-b", "entity-p", "entity-h-b", "p"))
	journal.add(t0.Add(4*time.Minute), producerHostsTestRunsOn("relation-p-a", "entity-p", "entity-h-a", "p"))
	journal.add(t0.Add(5*time.Minute), producerHostsTestInstance("entity-p", "p", "p", model.EntityUnchanged))

	graph := New()
	applyProducerHostsTestJournal(graph, journal.events)
	claims := graph.ProducerHostClaims()

	want := map[string][]string{"p": {"h-a", "h-b"}}
	if !reflect.DeepEqual(claims.SharedInstance, want) {
		t.Fatalf("unexpected shared instances: got %#v want %#v", claims.SharedInstance, want)
	}
	if len(claims.SharedHost) != 0 || len(claims.Indeterminate) != 0 || claims.Heard != 1 {
		t.Fatalf("unexpected claims: %#v", claims)
	}
}

func TestProducerHostClaimsIgnoreEventsWithoutProducer(t *testing.T) {
	var journal producerHostsTestJournal
	journal.add(t0, producerHostsTestInstance("entity-p", "p", "", model.EntityCreated))
	journal.add(t0.Add(1*time.Minute), producerHostsTestHost("entity-h", "h", "", model.EntityCreated))
	journal.add(t0.Add(2*time.Minute), producerHostsTestRunsOn("relation-p", "entity-p", "entity-h", ""))

	graph := New()
	applyProducerHostsTestJournal(graph, journal.events)
	claims := graph.ProducerHostClaims()

	if claims.Heard != 0 {
		t.Fatalf("producer-less events were heard: %#v", claims)
	}
	if len(claims.SharedHost) != 0 || len(claims.SharedInstance) != 0 || len(claims.Indeterminate) != 0 {
		t.Fatalf("producer-less events produced conflicts: %#v", claims)
	}
	if claims.Unattributed != 1 {
		t.Fatalf("unattributed count: got %d want 1", claims.Unattributed)
	}
}
