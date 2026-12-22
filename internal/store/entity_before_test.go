package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func seqOf(t testing.TB, s *Store, eventID string) uint64 {
	t.Helper()
	var seq uint64
	found := false
	if err := s.Scan(func(sq uint64, ev model.Event) error {
		id := ""
		if ev.Entity != nil {
			id = ev.Entity.EventID
		} else if ev.Relation != nil {
			id = ev.Relation.EventID
		}
		if id == eventID {
			seq = sq
			found = true
		}
		return nil
	}); err != nil {
		t.Fatalf("scan failed: %v", err)
	}
	if !found {
		t.Fatalf("event %q not found in log", eventID)
	}
	return seq
}

func TestEntityBefore(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created := mkEntityEvent("E", model.EntityCreated, ts(1))
	upd1 := mkEntityEvent("E", model.EntityAttributeUpdated, ts(2))
	upd1.Entity.Entity.Attributes = []model.KeyValue{{Key: "k", Value: model.StringValue("v1")}}
	rel1 := mkRelationEvent("E", "other", ts(3))
	upd2 := mkEntityEvent("E", model.EntityAttributeUpdated, ts(4))
	upd2.Entity.Entity.Attributes = []model.KeyValue{{Key: "k", Value: model.StringValue("v2")}}
	rel2 := mkRelationEvent("E", "other2", ts(5))

	if err := s.Append(created, upd1, rel1, upd2, rel2); err != nil {
		t.Fatalf("append failed: %v", err)
	}

	got, ok, err := s.EntityBefore(ctx, "E", seqOf(t, s, upd2.Entity.EventID))
	if err != nil {
		t.Fatalf("EntityBefore(second update seq) error: %v", err)
	}
	if !ok {
		t.Fatalf("EntityBefore(second update seq) returned ok=false, want the first update")
	}
	if !reflect.DeepEqual(got, upd1.Entity.Entity) {
		t.Fatalf("EntityBefore(second update seq) = %+v, want %+v", got, upd1.Entity.Entity)
	}

	got, ok, err = s.EntityBefore(ctx, "E", seqOf(t, s, upd1.Entity.EventID))
	if err != nil {
		t.Fatalf("EntityBefore(first update seq) error: %v", err)
	}
	if !ok {
		t.Fatalf("EntityBefore(first update seq) returned ok=false, want the created entity")
	}
	if got.ID != "E" || len(got.Attributes) != 0 {
		t.Fatalf("EntityBefore(first update seq) = %+v, want the created entity with no attributes", got)
	}

	_, ok, err = s.EntityBefore(ctx, "E", seqOf(t, s, created.Entity.EventID))
	if err != nil {
		t.Fatalf("EntityBefore(created seq) error: %v", err)
	}
	if ok {
		t.Fatalf("EntityBefore(created seq) returned ok=true, want ok=false (nothing before creation)")
	}

	_, ok, err = s.EntityBefore(ctx, "missing", 1<<32)
	if err != nil {
		t.Fatalf("EntityBefore(unknown id) error: %v", err)
	}
	if ok {
		t.Fatalf("EntityBefore(unknown id) returned ok=true, want ok=false")
	}

	got, ok, err = s.EntityBefore(ctx, "E", seqOf(t, s, rel2.Relation.EventID))
	if err != nil {
		t.Fatalf("EntityBefore(last relation seq) error: %v", err)
	}
	if !ok {
		t.Fatalf("EntityBefore(last relation seq) returned ok=false, want the second update")
	}
	if !reflect.DeepEqual(got, upd2.Entity.Entity) {
		t.Fatalf("EntityBefore(last relation seq) = %+v, want the second update %+v (a relation event must never be returned)", got, upd2.Entity.Entity)
	}
}

func TestEntityBeforeStepBound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	created := mkEntityEvent("E", model.EntityCreated, ts(1))
	if err := s.Append(created); err != nil {
		t.Fatalf("append failed: %v", err)
	}

	const n = 4100
	events := make([]model.Event, 0, n)
	for i := 0; i < n; i++ {
		events = append(events, mkRelationEvent("E", model.EntityID(fmt.Sprintf("other-%d", i)), ts(2)))
	}
	if err := s.Append(events...); err != nil {
		t.Fatalf("append failed: %v", err)
	}

	top := seqOf(t, s, events[len(events)-1].Relation.EventID) + 1
	_, ok, err := s.EntityBefore(ctx, "E", top)
	if err != nil {
		t.Fatalf("EntityBefore error: %v", err)
	}
	if ok {
		t.Fatalf("EntityBefore returned ok=true after %d relation rows, want ok=false at the %d-row bound", n, entityBeforeMaxSteps)
	}

	createdF := mkEntityEvent("F", model.EntityCreated, ts(3))
	fews := make([]model.Event, 0, 3)
	for i := 0; i < 3; i++ {
		fews = append(fews, mkRelationEvent("F", model.EntityID(fmt.Sprintf("peer-%d", i)), ts(4)))
	}
	if appErr := s.Append(createdF); appErr != nil {
		t.Fatalf("append failed: %v", appErr)
	}
	if appErr := s.Append(fews...); appErr != nil {
		t.Fatalf("append failed: %v", appErr)
	}
	topF := seqOf(t, s, fews[len(fews)-1].Relation.EventID) + 1
	got, ok, err := s.EntityBefore(ctx, "F", topF)
	if err != nil {
		t.Fatalf("EntityBefore error: %v", err)
	}
	if !ok {
		t.Fatalf("EntityBefore returned ok=false with only %d relation rows, want ok=true", len(fews))
	}
	if got.ID != "F" {
		t.Fatalf("EntityBefore returned entity %q, want %q", got.ID, "F")
	}
}

func TestEntityBeforeHonorsCancellation(t *testing.T) {
	s := newTestStore(t)

	created := mkEntityEvent("E", model.EntityCreated, ts(1))
	if err := s.Append(created); err != nil {
		t.Fatalf("append failed: %v", err)
	}
	const n = 1100
	events := make([]model.Event, 0, n)
	for i := 0; i < n; i++ {
		events = append(events, mkRelationEvent("E", model.EntityID(fmt.Sprintf("other-%d", i)), ts(2)))
	}
	if err := s.Append(events...); err != nil {
		t.Fatalf("append failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	top := seqOf(t, s, events[len(events)-1].Relation.EventID) + 1
	_, _, err := s.EntityBefore(ctx, "E", top)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("EntityBefore with canceled context returned error %v, want context.Canceled", err)
	}
}

func BenchmarkEntityBefore(b *testing.B) {
	s := newTestStore(b)
	ctx := context.Background()

	created := mkEntityEvent("E", model.EntityCreated, ts(1))
	if err := s.Append(created); err != nil {
		b.Fatalf("append failed: %v", err)
	}

	var lastUpdate model.Event
	for i := 0; i < 20; i++ {
		upd := mkEntityEvent("E", model.EntityAttributeUpdated, ts(int64(2+i)))
		upd.Entity.Entity.Attributes = []model.KeyValue{{Key: "k", Value: model.StringValue(fmt.Sprintf("v%d", i))}}
		batch := []model.Event{upd}
		for j := 0; j < 10; j++ {
			batch = append(batch, mkRelationEvent("E", model.EntityID(fmt.Sprintf("rel-%d-%d", i, j)), ts(int64(2+i))))
		}
		if err := s.Append(batch...); err != nil {
			b.Fatalf("append failed: %v", err)
		}
		lastUpdate = upd
	}

	tail := make([]model.Event, 0, 600)
	for i := 0; i < 600; i++ {
		tail = append(tail, mkRelationEvent("E", model.EntityID(fmt.Sprintf("tail-%d", i)), ts(40)))
	}
	if err := s.Append(tail...); err != nil {
		b.Fatalf("append failed: %v", err)
	}

	top := seqOf(b, s, tail[len(tail)-1].Relation.EventID) + 1
	wantSeq := seqOf(b, s, lastUpdate.Entity.EventID)
	got, ok, err := s.EntityBefore(ctx, "E", top)
	if err != nil {
		b.Fatalf("EntityBefore error: %v", err)
	}
	if !ok {
		b.Fatalf("EntityBefore returned ok=false, want the last update (seq %d)", wantSeq)
	}
	if !reflect.DeepEqual(got, lastUpdate.Entity.Entity) {
		b.Fatalf("EntityBefore returned %+v, want %+v", got, lastUpdate.Entity.Entity)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok, err := s.EntityBefore(ctx, "E", top); err != nil {
			b.Fatalf("EntityBefore error: %v", err)
		} else if !ok {
			b.Fatalf("EntityBefore returned ok=false")
		}
	}
}
