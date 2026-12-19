package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

const cvHostID = model.EntityID("01HOSTX")

var cvT0 = time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)

func cvKV(key, value string) model.KeyValue {
	return model.KeyValue{Key: key, Value: model.StringValue(value)}
}

func cvHostEntity(attrs ...model.KeyValue) model.Entity {
	return model.Entity{
		ID:         cvHostID,
		Type:       "host",
		Identity:   []model.KeyValue{cvKV("host.name", "x")},
		Attributes: attrs,
	}
}

func cvIfaceEntity(state string) model.Entity {
	return model.Entity{
		ID:         model.EntityID("01IFACEX"),
		Type:       "network.interface",
		Identity:   []model.KeyValue{cvKV("name", "eth0")},
		Attributes: []model.KeyValue{cvKV("oper_state", state)},
	}
}

func cvEvent(eventID string, ct model.ChangeType, e model.Entity, at time.Time, changed []string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		EventID:       eventID,
		ChangeType:    ct,
		Entity:        e,
		EventTime:     at,
		RecordedAt:    at,
		SchemaVersion: "1.0",
		ChangedKeys:   changed,
	}}
}

func cvHostEvents() []model.Event {
	return []model.Event{
		cvEvent("ev0", model.EntityCreated, cvHostEntity(cvKV("os", "linux"), cvKV("ver", "1")), cvT0, nil),
		cvEvent("ev1", model.EntityAttributeUpdated, cvHostEntity(cvKV("os", "linux"), cvKV("ver", "2")), cvT0.Add(10*time.Minute), []string{"ver"}),
		cvEvent("ev2", model.EntityAttributeUpdated, cvHostEntity(cvKV("os", "linux"), cvKV("ver", "2"), cvKV("region", "eu")), cvT0.Add(20*time.Minute), []string{"region"}),
		cvEvent("ev3", model.EntityAttributeUpdated, cvHostEntity(cvKV("ver", "2"), cvKV("region", "eu")), cvT0.Add(30*time.Minute), []string{"os"}),
	}
}

func cvServer(t *testing.T, events []model.Event, ents ...model.Entity) *Server {
	t.Helper()
	entities := make(map[model.EntityID]model.Entity, len(ents))
	for _, e := range ents {
		entities[e.ID] = e
	}
	byEntity := make(map[model.EntityID][]model.Event)
	for _, ev := range events {
		if ev.Entity != nil {
			id := ev.Entity.Entity.ID
			byEntity[id] = append(byEntity[id], ev)
		}
	}
	g := &fakeGraph{entities: entities, deleted: map[model.EntityID]bool{}}
	st := &fakeStore{byEntity: byEntity, byTime: events, horizon: cvT0.Add(time.Hour)}
	s := New(g, st)
	s.now = func() time.Time { return cvT0.Add(time.Hour) }
	return s
}

func (f *fakeStore) EntityBefore(ctx context.Context, id model.EntityID, seq uint64) (model.Entity, bool, error) {
	end := int(seq)
	if end > len(f.byTime) {
		end = len(f.byTime)
	}
	for i := end - 1; i >= 0; i-- {
		if f.byTime[i].Entity != nil && f.byTime[i].Entity.Entity.ID == id {
			return f.byTime[i].Entity.Entity, true, nil
		}
	}
	return model.Entity{}, false, nil
}

func TestRecentChangesCarriesChangedValues(t *testing.T) {
	s := cvServer(t, cvHostEvents(), cvHostEntity(cvKV("ver", "2"), cvKV("region", "eu")))
	ctx := context.Background()

	_, out, err := s.recentChanges(ctx, nil, RecentChangesInput{Window: "24h", Limit: 10})
	if err != nil {
		t.Fatalf("recentChanges returned error: %v", err)
	}
	if len(out.Changes) != 4 {
		t.Fatalf("expected 4 changes, got %d", len(out.Changes))
	}

	removed := out.Changes[0]
	if len(removed.ChangedValues) != 1 {
		t.Fatalf("expected 1 changed value for os removal, got %d", len(removed.ChangedValues))
	}
	osVC := removed.ChangedValues[0]
	if osVC.Key != "os" {
		t.Fatalf("expected key os, got %q", osVC.Key)
	}
	if osVC.Before == nil || osVC.Before.Value != "linux" {
		t.Fatalf("expected before linux for os removal, got %+v", osVC.Before)
	}
	if !osVC.BeforeKnown {
		t.Fatalf("expected before_known true for os removal, got false")
	}
	if osVC.After != nil {
		t.Fatalf("expected nil after for os removal, got %+v", osVC.After)
	}

	added := out.Changes[1]
	if len(added.ChangedValues) != 1 {
		t.Fatalf("expected 1 changed value for region addition, got %d", len(added.ChangedValues))
	}
	regionVC := added.ChangedValues[0]
	if regionVC.Key != "region" {
		t.Fatalf("expected key region, got %q", regionVC.Key)
	}
	if regionVC.Before != nil {
		t.Fatalf("expected nil before for region addition, got %+v", regionVC.Before)
	}
	if !regionVC.BeforeKnown {
		t.Fatalf("expected before_known true for region addition since prior state is known, got false")
	}
	if regionVC.After == nil || regionVC.After.Value != "eu" {
		t.Fatalf("expected after eu for region addition, got %+v", regionVC.After)
	}
	if regionVC.After.Type != "string" {
		t.Fatalf("expected type string for region addition, got %q", regionVC.After.Type)
	}

	updated := out.Changes[2]
	if len(updated.ChangedValues) != 1 {
		t.Fatalf("expected 1 changed value for ver update, got %d", len(updated.ChangedValues))
	}
	verVC := updated.ChangedValues[0]
	if verVC.Key != "ver" {
		t.Fatalf("expected key ver, got %q", verVC.Key)
	}
	if verVC.Before == nil || verVC.Before.Value != "1" {
		t.Fatalf("expected before 1 for ver update, got %+v", verVC.Before)
	}
	if !verVC.BeforeKnown {
		t.Fatalf("expected before_known true for ver update, got false")
	}
	if verVC.After == nil || verVC.After.Value != "2" {
		t.Fatalf("expected after 2 for ver update, got %+v", verVC.After)
	}

	created := out.Changes[3]
	if len(created.ChangedValues) != 0 {
		t.Fatalf("expected no changed values for created event, got %d", len(created.ChangedValues))
	}
}

func TestRecentChangesChangedValuesJSON(t *testing.T) {
	s := cvServer(t, cvHostEvents(), cvHostEntity(cvKV("ver", "2"), cvKV("region", "eu")))
	ctx := context.Background()

	_, out, err := s.recentChanges(ctx, nil, RecentChangesInput{Window: "24h", Limit: 10})
	if err != nil {
		t.Fatalf("recentChanges returned error: %v", err)
	}
	if len(out.Changes) != 4 {
		t.Fatalf("expected 4 changes, got %d", len(out.Changes))
	}

	addedJSON, err := json.Marshal(out.Changes[1])
	if err != nil {
		t.Fatalf("marshal added-key change failed: %v", err)
	}
	if !strings.Contains(string(addedJSON), `"before":null`) {
		t.Fatalf("expected \"before\":null in added-key change JSON, got %s", addedJSON)
	}
	if !strings.Contains(string(addedJSON), `"before_known":true`) {
		t.Fatalf("expected \"before_known\":true in added-key change JSON, got %s", addedJSON)
	}

	createdJSON, err := json.Marshal(out.Changes[3])
	if err != nil {
		t.Fatalf("marshal created change failed: %v", err)
	}
	if strings.Contains(string(createdJSON), "changed_values") {
		t.Fatalf("expected changed_values to be omitted for change without values, got %s", createdJSON)
	}

	unknown := cvServer(t, []model.Event{cvHostEvents()[1]}, cvHostEntity(cvKV("os", "linux"), cvKV("ver", "2")))
	_, unknownOut, err := unknown.recentChanges(ctx, nil, RecentChangesInput{Window: "24h", Limit: 10})
	if err != nil {
		t.Fatalf("recentChanges returned error: %v", err)
	}
	if len(unknownOut.Changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(unknownOut.Changes))
	}
	unknownJSON, err := json.Marshal(unknownOut.Changes[0])
	if err != nil {
		t.Fatalf("marshal before-unknown change failed: %v", err)
	}
	if !strings.Contains(string(unknownJSON), `"before_known":false`) {
		t.Fatalf("expected \"before_known\":false in before-unknown change JSON, got %s", unknownJSON)
	}
}

func TestRecentChangesBeforeUnknownIsNull(t *testing.T) {
	events := []model.Event{cvHostEvents()[1]}
	s := cvServer(t, events, cvHostEntity(cvKV("os", "linux"), cvKV("ver", "2")))
	ctx := context.Background()

	_, out, err := s.recentChanges(ctx, nil, RecentChangesInput{Window: "24h", Limit: 10})
	if err != nil {
		t.Fatalf("recentChanges returned error: %v", err)
	}
	if len(out.Changes) != 1 {
		t.Fatalf("expected 1 change, got %d", len(out.Changes))
	}
	changes := out.Changes[0].ChangedValues
	if len(changes) != 1 {
		t.Fatalf("expected 1 changed value, got %d", len(changes))
	}
	if changes[0].Key != "ver" {
		t.Fatalf("expected key ver, got %q", changes[0].Key)
	}
	if changes[0].Before != nil {
		t.Fatalf("expected nil before when prior state is unknown, got %+v", changes[0].Before)
	}
	if changes[0].BeforeKnown {
		t.Fatalf("expected before_known false when prior state is unknown, got true")
	}
	if changes[0].After == nil || changes[0].After.Value != "2" {
		t.Fatalf("expected after 2, got %+v", changes[0].After)
	}
}

func TestGraphDiffCarriesChangedValues(t *testing.T) {
	s := cvServer(t, cvHostEvents(), cvHostEntity(cvKV("ver", "2"), cvKV("region", "eu")))
	ctx := context.Background()

	_, out, err := s.graphDiff(ctx, nil, GraphDiffInput{
		From: cvT0.Add(5 * time.Minute).Format(time.RFC3339),
		To:   cvT0.Add(time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("graphDiff returned error: %v", err)
	}
	if len(out.EntitiesChanged) != 1 {
		t.Fatalf("expected 1 changed entity, got %d", len(out.EntitiesChanged))
	}
	values := out.EntitiesChanged[0].ChangedValues
	if len(values) != 3 {
		t.Fatalf("expected 3 changed values (os, region, ver), got %d: %+v", len(values), values)
	}

	wantKeys := []string{"os", "region", "ver"}
	for i, want := range wantKeys {
		if values[i].Key != want {
			t.Fatalf("expected changed value %d key %q, got %q", i, want, values[i].Key)
		}
	}

	if values[0].Before == nil || values[0].Before.Value != "linux" {
		t.Fatalf("expected os before linux, got %+v", values[0].Before)
	}
	if !values[0].BeforeKnown {
		t.Fatalf("expected os before_known true, got false")
	}
	if values[0].After != nil {
		t.Fatalf("expected os after nil, got %+v", values[0].After)
	}

	if values[1].Before != nil {
		t.Fatalf("expected region before nil, got %+v", values[1].Before)
	}
	if !values[1].BeforeKnown {
		t.Fatalf("expected region before_known true since prior state is known, got false")
	}
	if values[1].After == nil || values[1].After.Value != "eu" {
		t.Fatalf("expected region after eu, got %+v", values[1].After)
	}

	if values[2].Before == nil || values[2].Before.Value != "1" {
		t.Fatalf("expected ver before 1, got %+v", values[2].Before)
	}
	if !values[2].BeforeKnown {
		t.Fatalf("expected ver before_known true, got false")
	}
	if values[2].After == nil || values[2].After.Value != "2" {
		t.Fatalf("expected ver after 2, got %+v", values[2].After)
	}

	for i, vc := range values {
		if vc.Before != nil && vc.After != nil && *vc.Before == *vc.After {
			t.Fatalf("changed value %d (key %q) has identical before and after; unchanged keys must be absent", i, vc.Key)
		}
	}
}

func TestGraphDiffChangedValuesAliasKey(t *testing.T) {
	events := []model.Event{
		cvEvent("evA", model.EntityCreated, cvIfaceEntity("up"), cvT0, nil),
		cvEvent("evB", model.EntityAttributeUpdated, cvIfaceEntity("down"), cvT0.Add(10*time.Minute), []string{"oper_state"}),
	}
	s := cvServer(t, events, cvIfaceEntity("down"))
	ctx := context.Background()

	_, rc, err := s.recentChanges(ctx, nil, RecentChangesInput{Window: "24h", Limit: 10})
	if err != nil {
		t.Fatalf("recentChanges returned error: %v", err)
	}
	if len(rc.Changes) == 0 {
		t.Fatalf("expected at least one change, got none")
	}
	rcValues := rc.Changes[0].ChangedValues
	if len(rcValues) != 1 {
		t.Fatalf("expected 1 changed value in recent_changes, got %d", len(rcValues))
	}
	if rcValues[0].Key != "network.interface.operational_state" {
		t.Fatalf("expected aliased key network.interface.operational_state in recent_changes, got %q", rcValues[0].Key)
	}
	if rcValues[0].Before == nil || rcValues[0].Before.Value != "up" {
		t.Fatalf("expected before up in recent_changes, got %+v", rcValues[0].Before)
	}
	if !rcValues[0].BeforeKnown {
		t.Fatalf("expected before_known true in recent_changes, got false")
	}
	if rcValues[0].After == nil || rcValues[0].After.Value != "down" {
		t.Fatalf("expected after down in recent_changes, got %+v", rcValues[0].After)
	}

	_, gd, err := s.graphDiff(ctx, nil, GraphDiffInput{
		From: cvT0.Add(5 * time.Minute).Format(time.RFC3339),
		To:   cvT0.Add(time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("graphDiff returned error: %v", err)
	}
	if len(gd.EntitiesChanged) != 1 {
		t.Fatalf("expected 1 changed entity in graph_diff, got %d", len(gd.EntitiesChanged))
	}
	gdValues := gd.EntitiesChanged[0].ChangedValues
	if len(gdValues) != 1 {
		t.Fatalf("expected 1 changed value in graph_diff, got %d", len(gdValues))
	}
	if gdValues[0].Key != "network.interface.operational_state" {
		t.Fatalf("expected aliased key network.interface.operational_state in graph_diff, got %q", gdValues[0].Key)
	}
	if !gdValues[0].BeforeKnown {
		t.Fatalf("expected before_known true in graph_diff, got false")
	}
}
