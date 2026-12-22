package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/store"
)

// EntityBefore walks backwards from seq, returning the most recent entity
// snapshot at a sequence strictly below seq for the given id.
func (f *fakeEventReader) EntityBefore(_ context.Context, id model.EntityID, seq uint64) (model.Entity, bool, error) {
	for s := seq; s > 1; {
		s--
		ev, ok := f.events[s]
		if !ok || ev.Entity == nil {
			continue
		}
		if ev.Entity.Entity.ID == id {
			return ev.Entity.Entity, true, nil
		}
	}
	return model.Entity{}, false, nil
}

// cvTime returns a timestamp inside the test window, one minute per sequence.
func cvTime(minute int) time.Time {
	return time.Date(2026, 1, 14, 13, minute, 0, 0, time.UTC)
}

// cvEntry builds a tagged time index entry for the given sequence.
func cvEntry(seq uint64, changeType model.ChangeType) store.TimeIndexEntry {
	return store.TimeIndexEntry{Seq: seq, ChangeType: changeType, Tagged: true}
}

// cvEntityEvent builds an entity event for id with the given attribute snapshot.
func cvEntityEvent(eventID, id, entityType string, changeType model.ChangeType, attrs []model.KeyValue, changedKeys []string, at time.Time) *model.EntityEvent {
	return &model.EntityEvent{
		EventID:     eventID,
		ChangeType:  changeType,
		Entity:      model.Entity{ID: model.EntityID(id), Type: entityType, Attributes: attrs},
		EventTime:   at,
		RecordedAt:  at,
		ChangedKeys: changedKeys,
	}
}

// cvNode returns the change event of an edge, failing the test when absent.
func cvNode(t *testing.T, edge generated.ChangeEdge, label string) *generated.ChangeEvent {
	t.Helper()
	if edge.Node == nil {
		t.Fatalf("%s edge has a nil node", label)
	}
	return edge.Node
}

// cvFindChange returns the value change for key, failing when missing.
func cvFindChange(t *testing.T, values []generated.ValueChange, key string) generated.ValueChange {
	t.Helper()
	for _, vc := range values {
		if vc.Key == key {
			return vc
		}
	}
	t.Fatalf("changed values %v do not include key %q", values, key)
	return generated.ValueChange{}
}

func TestRecentChangesChangedValues(t *testing.T) {
	at1 := cvTime(1)
	at2 := cvTime(2)
	at3 := cvTime(3)
	at4 := cvTime(4)
	at5 := cvTime(5)

	ver1 := model.KeyValue{Key: "ver", Value: model.StringValue("1")}
	ver2 := model.KeyValue{Key: "ver", Value: model.StringValue("2")}
	osLinux := model.KeyValue{Key: "os", Value: model.StringValue("linux")}
	regionEU := model.KeyValue{Key: "region", Value: model.StringValue("eu")}

	events := map[uint64]model.Event{
		1: {Entity: cvEntityEvent("e1", "h1", "host", model.EntityCreated,
			[]model.KeyValue{ver1, osLinux}, nil, at1)},
		2: {Entity: cvEntityEvent("e2", "h1", "host", model.EntityAttributeUpdated,
			[]model.KeyValue{ver2, osLinux}, []string{"ver"}, at2)},
		3: {Entity: cvEntityEvent("e3", "h1", "host", model.EntityAttributeUpdated,
			[]model.KeyValue{ver2, osLinux, regionEU}, []string{"region"}, at3)},
		4: {Relation: &model.RelationEvent{
			EventID:    "e4",
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:   model.RelationID("rel-1"),
				Type: "host_runs",
				From: model.EntityID("h1"),
				To:   model.EntityID("h2"),
			},
			EventTime:  at4,
			RecordedAt: at4,
		}},
		5: {Entity: cvEntityEvent("e5", "h1", "host", model.EntityAttributeUpdated,
			[]model.KeyValue{ver2, regionEU}, []string{"os"}, at5)},
	}

	reader := &fakeEventReader{
		journal: "cv-main",
		entries: []store.TimeIndexEntry{
			cvEntry(5, model.EntityAttributeUpdated),
			cvEntry(4, model.RelationAdded),
			cvEntry(3, model.EntityAttributeUpdated),
			cvEntry(2, model.EntityAttributeUpdated),
			cvEntry(1, model.EntityCreated),
		},
		events: events,
	}

	r := newTestResolver(reader)
	conn, err := r.RecentChanges(testCtx, nil, &testFrom, &testTo, nil, nil, nil, false, nil, nil)
	if err != nil {
		t.Fatalf("RecentChanges returned an error: %v", err)
	}
	if conn == nil {
		t.Fatalf("RecentChanges returned a nil connection")
	}
	if len(conn.Edges) != 5 {
		t.Fatalf("expected 5 edges, got %d", len(conn.Edges))
	}

	// Edges are newest-first: [seq5, seq4, seq3, seq2, seq1].
	seq5 := cvNode(t, conn.Edges[0], "seq 5")
	vcOS := cvFindChange(t, seq5.ChangedValues, "os")
	if !vcOS.BeforeKnown {
		t.Fatalf("seq 5 os beforeKnown = false, want true")
	}
	if vcOS.Before == nil || vcOS.Before.Value != "linux" {
		t.Fatalf("seq 5 os before = %v, want \"linux\"", vcOS.Before)
	}
	if vcOS.After != nil {
		t.Fatalf("seq 5 os after = %v, want nil", vcOS.After)
	}

	seq4 := cvNode(t, conn.Edges[1], "seq 4")
	if seq4.ChangedValues == nil {
		t.Fatalf("seq 4 relation edge has a nil ChangedValues slice, want non-nil empty")
	}
	if len(seq4.ChangedValues) != 0 {
		t.Fatalf("seq 4 relation edge has %d changed values, want 0", len(seq4.ChangedValues))
	}

	seq3 := cvNode(t, conn.Edges[2], "seq 3")
	vcRegion := cvFindChange(t, seq3.ChangedValues, "region")
	if !vcRegion.BeforeKnown {
		t.Fatalf("seq 3 region beforeKnown = false, want true for an added key with a known prior state")
	}
	if vcRegion.Before != nil {
		t.Fatalf("seq 3 region before = %v, want nil", vcRegion.Before)
	}
	if vcRegion.After == nil || vcRegion.After.Value != "eu" {
		t.Fatalf("seq 3 region after = %v, want \"eu\"", vcRegion.After)
	}

	seq2 := cvNode(t, conn.Edges[3], "seq 2")
	vcVer := cvFindChange(t, seq2.ChangedValues, "ver")
	if !vcVer.BeforeKnown {
		t.Fatalf("seq 2 ver beforeKnown = false, want true")
	}
	if vcVer.Before == nil || vcVer.Before.Value != "1" {
		t.Fatalf("seq 2 ver before = %v, want \"1\"", vcVer.Before)
	}
	if vcVer.After == nil || vcVer.After.Value != "2" {
		t.Fatalf("seq 2 ver after = %v, want \"2\"", vcVer.After)
	}

	seq1 := cvNode(t, conn.Edges[4], "seq 1")
	if seq1.ChangedValues == nil {
		t.Fatalf("seq 1 created edge has a nil ChangedValues slice, want non-nil empty")
	}
	if len(seq1.ChangedValues) != 0 {
		t.Fatalf("seq 1 created edge has %d changed values, want 0", len(seq1.ChangedValues))
	}
}

func TestRecentChangesChangedValuesAliasKey(t *testing.T) {
	at1 := cvTime(1)
	at2 := cvTime(2)

	up := model.KeyValue{Key: "oper_state", Value: model.StringValue("up")}
	down := model.KeyValue{Key: "oper_state", Value: model.StringValue("down")}

	events := map[uint64]model.Event{
		1: {Entity: cvEntityEvent("e1", "eth0", "network.interface", model.EntityCreated,
			[]model.KeyValue{up}, nil, at1)},
		2: {Entity: cvEntityEvent("e2", "eth0", "network.interface", model.EntityAttributeUpdated,
			[]model.KeyValue{down}, []string{"oper_state"}, at2)},
	}

	reader := &fakeEventReader{
		journal: "cv-alias",
		entries: []store.TimeIndexEntry{
			cvEntry(2, model.EntityAttributeUpdated),
			cvEntry(1, model.EntityCreated),
		},
		events: events,
	}

	r := newTestResolver(reader)
	conn, err := r.RecentChanges(testCtx, nil, &testFrom, &testTo, nil, nil, nil, false, nil, nil)
	if err != nil {
		t.Fatalf("RecentChanges returned an error: %v", err)
	}
	if conn == nil {
		t.Fatalf("RecentChanges returned a nil connection")
	}
	if len(conn.Edges) != 2 {
		t.Fatalf("expected 2 edges, got %d", len(conn.Edges))
	}

	seq2 := cvNode(t, conn.Edges[0], "seq 2")
	vcOper := cvFindChange(t, seq2.ChangedValues, "network.interface.operational_state")
	if !vcOper.BeforeKnown {
		t.Fatalf("operational_state beforeKnown = false, want true")
	}
	if vcOper.Before == nil || vcOper.Before.Value != "up" {
		t.Fatalf("operational_state before = %v, want \"up\"", vcOper.Before)
	}
	if vcOper.After == nil || vcOper.After.Value != "down" {
		t.Fatalf("operational_state after = %v, want \"down\"", vcOper.After)
	}
}

func TestRecentChangesChangedValuesMissingEarlierEvents(t *testing.T) {
	at2 := cvTime(2)

	ver2 := model.KeyValue{Key: "ver", Value: model.StringValue("2")}
	osLinux := model.KeyValue{Key: "os", Value: model.StringValue("linux")}

	events := map[uint64]model.Event{
		2: {Entity: cvEntityEvent("e2", "h1", "host", model.EntityAttributeUpdated,
			[]model.KeyValue{ver2, osLinux}, []string{"ver"}, at2)},
	}

	reader := &fakeEventReader{
		journal: "cv-missing",
		entries: []store.TimeIndexEntry{cvEntry(2, model.EntityAttributeUpdated)},
		events:  events,
	}

	r := newTestResolver(reader)
	conn, err := r.RecentChanges(testCtx, nil, &testFrom, &testTo, nil, nil, nil, false, nil, nil)
	if err != nil {
		t.Fatalf("RecentChanges returned an error: %v", err)
	}
	if conn == nil {
		t.Fatalf("RecentChanges returned a nil connection")
	}
	if len(conn.Edges) != 1 {
		t.Fatalf("expected 1 edge, got %d", len(conn.Edges))
	}

	seq2 := cvNode(t, conn.Edges[0], "seq 2")
	vcVer := cvFindChange(t, seq2.ChangedValues, "ver")
	if vcVer.BeforeKnown {
		t.Fatalf("ver beforeKnown = true, want false when earlier events are missing")
	}
	if vcVer.Before != nil {
		t.Fatalf("ver before = %v, want nil when earlier events are missing", vcVer.Before)
	}
	if vcVer.After == nil || vcVer.After.Value != "2" {
		t.Fatalf("ver after = %v, want \"2\"", vcVer.After)
	}
}
