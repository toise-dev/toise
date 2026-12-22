package netdiff

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func hostEntity(id model.EntityID) model.Entity {
	return model.Entity{ID: id, Type: "host"}
}

func entityEvent(ct model.ChangeType, id model.EntityID) model.Event {
	return model.Event{Entity: &model.EntityEvent{ChangeType: ct, Entity: hostEntity(id)}}
}

func relationEvent(ct model.ChangeType, id model.RelationID) model.Event {
	return model.Event{Relation: &model.RelationEvent{ChangeType: ct, Relation: model.Relation{ID: id, Type: "runs_on"}}}
}

func entries(evs []model.Event) []Entry {
	out := make([]Entry, 0, len(evs))
	for i, ev := range evs {
		out = append(out, Entry{Seq: uint64(i + 1), Event: ev})
	}
	return out
}

func attrEvent(id model.EntityID, attrs []model.KeyValue, changedKeys ...string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		ChangeType:  model.EntityAttributeUpdated,
		Entity:      model.Entity{ID: id, Type: "host", Attributes: attrs},
		ChangedKeys: changedKeys,
	}}
}

func valueStr(v *model.Value) string {
	if v == nil {
		return "<nil>"
	}
	return v.Display()
}

type fakeReader struct {
	entities map[model.EntityID]model.Entity
	ids      []model.EntityID
	seqs     []uint64
	err      error
}

func (f *fakeReader) EntityBefore(_ context.Context, id model.EntityID, seq uint64) (model.Entity, bool, error) {
	f.ids = append(f.ids, id)
	f.seqs = append(f.seqs, seq)
	if f.err != nil {
		return model.Entity{}, false, f.err
	}
	e, ok := f.entities[id]
	return e, ok, nil
}

func TestFold(t *testing.T) {
	tests := []struct {
		name  string
		evs   []model.Event
		f     Filter
		limit int
		check func(t *testing.T, r Result)
	}{
		{
			name: "created only",
			evs:  []model.Event{entityEvent(model.EntityCreated, "h1")},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesCreated) != 1 || r.EntitiesCreated[0].ID != "h1" {
					t.Fatalf("created = %+v", r.EntitiesCreated)
				}
				if r.Totals.EntitiesCreated != 1 || r.Totals != (Totals{EntitiesCreated: 1}) {
					t.Fatalf("totals = %+v", r.Totals)
				}
			},
		},
		{
			name: "created then deleted is transient",
			evs: []model.Event{
				entityEvent(model.EntityCreated, "h1"),
				entityEvent(model.EntityDeleted, "h1"),
			},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesTransient) != 1 || r.Totals.EntitiesTransient != 1 {
					t.Fatalf("transient = %+v totals = %+v", r.EntitiesTransient, r.Totals)
				}
				if len(r.EntitiesCreated) != 0 || len(r.EntitiesDeleted) != 0 {
					t.Fatalf("unexpected buckets: %+v", r)
				}
			},
		},
		{
			name: "deleted with liveness expiry keeps reason and source",
			evs: []model.Event{{
				Entity: &model.EntityEvent{
					ChangeType: model.EntityDeleted, Entity: hostEntity("h1"),
					DeleteReason: "expired", DeleteSource: model.DeleteSourceLivenessExpiry,
				},
			}},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesDeleted) != 1 {
					t.Fatalf("deleted = %+v", r.EntitiesDeleted)
				}
				d := r.EntitiesDeleted[0]
				if d.DeleteReason != "expired" || d.DeleteSource != model.DeleteSourceLivenessExpiry {
					t.Fatalf("deleted = %+v", d)
				}
			},
		},
		{
			name: "attribute updated yields public sorted keys",
			evs: []model.Event{{
				Entity: &model.EntityEvent{
					ChangeType: model.EntityAttributeUpdated, Entity: hostEntity("h1"),
					ChangedKeys: []string{"zeta", "alpha"},
				},
			}},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesChanged) != 1 {
					t.Fatalf("changed = %+v", r.EntitiesChanged)
				}
				c := r.EntitiesChanged[0]
				if len(c.ChangedKeys) != 2 ||
					c.ChangedKeys[0] != model.PublicKey("host", "alpha") ||
					c.ChangedKeys[1] != model.PublicKey("host", "zeta") {
					t.Fatalf("keys = %+v", c.ChangedKeys)
				}
				if c.StateChanged {
					t.Fatal("state changed unexpectedly")
				}
			},
		},
		{
			name: "heartbeat only yields nothing",
			evs:  []model.Event{entityEvent(model.EntityUnchanged, "h1")},
			check: func(t *testing.T, r Result) {
				if r.Totals != (Totals{}) {
					t.Fatalf("totals = %+v", r.Totals)
				}
			},
		},
		{
			name: "relation lifecycles",
			evs: []model.Event{
				relationEvent(model.RelationAdded, "r1"),
				relationEvent(model.RelationRemoved, "r2"),
				relationEvent(model.RelationAttributeChanged, "r3"),
				relationEvent(model.RelationAdded, "r4"),
				relationEvent(model.RelationRemoved, "r4"),
			},
			check: func(t *testing.T, r Result) {
				want := Totals{RelationsAdded: 1, RelationsRemoved: 1, RelationsChanged: 1, RelationsTransient: 1}
				if r.Totals != want {
					t.Fatalf("totals = %+v want %+v", r.Totals, want)
				}
			},
		},
		{
			name: "entity type filter restricts buckets and totals",
			evs: []model.Event{
				entityEvent(model.EntityCreated, "h1"),
				{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: model.Entity{ID: "p1", Type: "process"}}},
			},
			f: Filter{EntityType: "host"},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesCreated) != 1 || r.EntitiesCreated[0].Type != "host" {
					t.Fatalf("created = %+v", r.EntitiesCreated)
				}
				if r.Totals.EntitiesCreated != 1 {
					t.Fatalf("totals = %+v", r.Totals)
				}
			},
		},
		{
			name: "entity type filter accepts the public type name",
			evs: []model.Event{
				{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: model.Entity{ID: "p1", Type: "pod"}}},
			},
			f: Filter{EntityType: "k8s.pod"},
			check: func(t *testing.T, r Result) {
				if r.Totals.EntitiesCreated != 1 {
					t.Fatalf("k8s.pod did not match the stored pod spelling: %+v", r.Totals)
				}
			},
		},
		{
			name: "limit truncates but totals stay full",
			evs: []model.Event{
				entityEvent(model.EntityCreated, "h1"),
				entityEvent(model.EntityCreated, "h2"),
				entityEvent(model.EntityCreated, "h3"),
			},
			limit: 2,
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesCreated) != 2 || !r.Truncated {
					t.Fatalf("created = %+v truncated = %v", r.EntitiesCreated, r.Truncated)
				}
				if r.Totals.EntitiesCreated != 3 {
					t.Fatalf("totals = %+v", r.Totals)
				}
			},
		},
		{
			name: "zero limit means no limit",
			evs: []model.Event{
				entityEvent(model.EntityCreated, "h1"),
				entityEvent(model.EntityCreated, "h2"),
			},
			check: func(t *testing.T, r Result) {
				if len(r.EntitiesCreated) != 2 || r.Truncated {
					t.Fatalf("created = %+v truncated = %v", r.EntitiesCreated, r.Truncated)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.check(t, Fold(entries(tt.evs), tt.f, tt.limit))
		})
	}
}

func TestSummaryZero(t *testing.T) {
	if got := Summary(Totals{}); got != "No net change between the two instants." {
		t.Fatalf("got %q", got)
	}
}

func TestHorizonWarning(t *testing.T) {
	horizon := time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)
	after := horizon.Add(time.Hour)
	before := horizon.Add(-time.Hour)
	tests := []struct {
		name    string
		horizon time.Time
		from    time.Time
		to      time.Time
		want    string // "", "empty", or "partial"
	}{
		{"zero horizon", time.Time{}, before, after, ""},
		{"window after horizon", horizon, after, after.Add(time.Hour), ""},
		{"window straddles horizon", horizon, before, after, "partial"},
		{"window entirely before horizon", horizon, before.Add(-time.Hour), before, "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HorizonWarning(tt.horizon, tt.from, tt.to)
			switch tt.want {
			case "":
				if got != "" {
					t.Fatalf("got %q", got)
				}
			case "empty":
				if !strings.HasPrefix(got, "EMPTY BY RETENTION") {
					t.Fatalf("got %q", got)
				}
			case "partial":
				if !strings.HasPrefix(got, "PARTIAL BY RETENTION") {
					t.Fatalf("got %q", got)
				}
			}
		})
	}
}

func TestAttributeChanges(t *testing.T) {
	tests := []struct {
		name   string
		before *model.Entity
		after  model.Entity
		keys   []string
		want   []struct {
			key         string
			before      string
			after       string
			beforeKnown bool
		}
	}{
		{
			name:   "added key",
			before: &model.Entity{ID: "h1", Type: "host"},
			after: model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.StringValue("new")},
			}},
			keys: []string{"a"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: model.PublicKey("host", "a"), before: "<nil>", after: "new", beforeKnown: true},
			},
		},
		{
			name: "removed key",
			before: &model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.StringValue("old")},
			}},
			after: model.Entity{ID: "h1", Type: "host"},
			keys:  []string{"a"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: model.PublicKey("host", "a"), before: "old", after: "<nil>", beforeKnown: true},
			},
		},
		{
			name: "modified key",
			before: &model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.IntValue(1)},
			}},
			after: model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.IntValue(2)},
			}},
			keys: []string{"a"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: model.PublicKey("host", "a"), before: "1", after: "2", beforeKnown: true},
			},
		},
		{
			name: "unchanged other keys ignored",
			before: &model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.StringValue("1")},
				{Key: "b", Value: model.StringValue("2")},
			}},
			after: model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.StringValue("3")},
				{Key: "b", Value: model.StringValue("2")},
			}},
			keys: []string{"a"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: model.PublicKey("host", "a"), before: "1", after: "3", beforeKnown: true},
			},
		},
		{
			name: "alias key mapped to public spelling",
			before: &model.Entity{ID: "nic1", Type: model.TypeNetworkInterface, Attributes: []model.KeyValue{
				{Key: "oper_state", Value: model.StringValue("up")},
			}},
			after: model.Entity{ID: "nic1", Type: model.TypeNetworkInterface, Attributes: []model.KeyValue{
				{Key: "oper_state", Value: model.StringValue("down")},
			}},
			keys: []string{"oper_state"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: "network.interface.operational_state", before: "up", after: "down", beforeKnown: true},
			},
		},
		{
			name: "missing before state leaves before unknown",
			after: model.Entity{ID: "h1", Type: "host", Attributes: []model.KeyValue{
				{Key: "a", Value: model.StringValue("new")},
			}},
			keys: []string{"a"},
			want: []struct {
				key         string
				before      string
				after       string
				beforeKnown bool
			}{
				{key: model.PublicKey("host", "a"), before: "<nil>", after: "new", beforeKnown: false},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var prev []model.KeyValue
			beforeKnown := false
			if tt.before != nil {
				prev = tt.before.Attributes
				beforeKnown = true
			}
			got := AttributeChanges(tt.after.Type, prev, tt.after.Attributes, beforeKnown, tt.keys)
			if len(got) != len(tt.want) {
				t.Fatalf("changes = %+v want %d entries", got, len(tt.want))
			}
			for i, w := range tt.want {
				if got[i].Key != w.key {
					t.Fatalf("change %d key = %q want %q", i, got[i].Key, w.key)
				}
				if valueStr(got[i].Before) != w.before || valueStr(got[i].After) != w.after {
					t.Fatalf("change %d = %s -> %s want %s -> %s", i,
						valueStr(got[i].Before), valueStr(got[i].After), w.before, w.after)
				}
				if got[i].BeforeKnown != w.beforeKnown {
					t.Fatalf("change %d BeforeKnown = %v want %v", i, got[i].BeforeKnown, w.beforeKnown)
				}
			}
		})
	}
}

func TestFoldRecordsFirstSeqAndStoredKeys(t *testing.T) {
	keyEvent := func(key string) model.Event {
		return model.Event{Entity: &model.EntityEvent{
			ChangeType:  model.EntityAttributeUpdated,
			Entity:      hostEntity("h1"),
			ChangedKeys: []string{key},
		}}
	}
	r := Fold([]Entry{
		{Seq: 7, Event: keyEvent("a")},
		{Seq: 9, Event: keyEvent("b")},
	}, Filter{}, 0)
	if len(r.EntitiesChanged) != 1 {
		t.Fatalf("changed = %+v", r.EntitiesChanged)
	}
	if got := r.EntitiesChanged[0].FirstSeq; got != 7 {
		t.Fatalf("FirstSeq = %d want 7", got)
	}

	nicEvent := model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityAttributeUpdated,
		Entity: model.Entity{
			ID: "nic1", Type: model.TypeNetworkInterface,
			Attributes: []model.KeyValue{{Key: "oper_state", Value: model.StringValue("up")}},
		},
		ChangedKeys: []string{"oper_state"},
	}}
	r = Fold(entries([]model.Event{nicEvent}), Filter{}, 0)
	if len(r.EntitiesChanged) != 1 {
		t.Fatalf("changed = %+v", r.EntitiesChanged)
	}
	if keys := r.EntitiesChanged[0].ChangedKeys; len(keys) != 1 || keys[0] != "network.interface.operational_state" {
		t.Fatalf("ChangedKeys = %+v", keys)
	}
	reader := &fakeReader{entities: map[model.EntityID]model.Entity{
		"nic1": {
			ID: "nic1", Type: model.TypeNetworkInterface,
			Attributes: []model.KeyValue{{Key: "oper_state", Value: model.StringValue("down")}},
		},
	}}
	if err := FillValues(context.Background(), reader, &r); err != nil {
		t.Fatalf("FillValues: %v", err)
	}
	values := r.EntitiesChanged[0].Values
	if len(values) != 1 || values[0].Key != "network.interface.operational_state" {
		t.Fatalf("Values = %+v", values)
	}
	if valueStr(values[0].Before) != "down" || valueStr(values[0].After) != "up" {
		t.Fatalf("Values[0] = %s -> %s", valueStr(values[0].Before), valueStr(values[0].After))
	}
}

func TestFoldFirstSeqIsSmallestSeq(t *testing.T) {
	keyEvent := func(key string) model.Event {
		return model.Event{Entity: &model.EntityEvent{
			ChangeType:  model.EntityAttributeUpdated,
			Entity:      hostEntity("h1"),
			ChangedKeys: []string{key},
		}}
	}
	r := Fold([]Entry{
		{Seq: 9, Event: keyEvent("a")},
		{Seq: 4, Event: keyEvent("b")},
		{Seq: 6, Event: keyEvent("c")},
	}, Filter{}, 0)
	if len(r.EntitiesChanged) != 1 {
		t.Fatalf("changed = %+v", r.EntitiesChanged)
	}
	if got := r.EntitiesChanged[0].FirstSeq; got != 4 {
		t.Fatalf("FirstSeq = %d want the smallest seq 4", got)
	}

	r = Fold([]Entry{
		{Seq: 4, Event: keyEvent("a")},
		{Seq: 9, Event: keyEvent("b")},
		{Seq: 6, Event: keyEvent("c")},
	}, Filter{}, 0)
	if len(r.EntitiesChanged) != 1 {
		t.Fatalf("changed = %+v", r.EntitiesChanged)
	}
	if got := r.EntitiesChanged[0].FirstSeq; got != 4 {
		t.Fatalf("FirstSeq = %d want the smallest seq 4", got)
	}
}

func TestFillValues(t *testing.T) {
	sentinel := errors.New("boom")
	newState := func() []model.Event {
		return []model.Event{
			attrEvent("h1", []model.KeyValue{
				{Key: "a", Value: model.StringValue("new-a")},
			}, "a"),
			attrEvent("h1", []model.KeyValue{
				{Key: "a", Value: model.StringValue("new-a")},
				{Key: "b", Value: model.StringValue("new-b")},
			}, "b"),
		}
	}
	tests := []struct {
		name    string
		reader  *fakeReader
		wantErr error
		check   func(t *testing.T, r Result)
	}{
		{
			name: "before state resolved from reader",
			reader: &fakeReader{entities: map[model.EntityID]model.Entity{
				"h1": {ID: "h1", Type: "host", Attributes: []model.KeyValue{
					{Key: "a", Value: model.StringValue("old-a")},
					{Key: "b", Value: model.StringValue("old-b")},
				}},
			}},
			check: func(t *testing.T, r Result) {
				values := r.EntitiesChanged[0].Values
				if len(values) != 2 {
					t.Fatalf("values = %+v", values)
				}
				if valueStr(values[0].Before) != "old-a" || valueStr(values[0].After) != "new-a" {
					t.Fatalf("values[0] = %s -> %s", valueStr(values[0].Before), valueStr(values[0].After))
				}
				if valueStr(values[1].Before) != "old-b" || valueStr(values[1].After) != "new-b" {
					t.Fatalf("values[1] = %s -> %s", valueStr(values[1].Before), valueStr(values[1].After))
				}
				for i, v := range values {
					if !v.BeforeKnown {
						t.Fatalf("values[%d].BeforeKnown = false want true", i)
					}
				}
			},
		},
		{
			name: "added key with found before state keeps before known",
			reader: &fakeReader{entities: map[model.EntityID]model.Entity{
				"h1": {ID: "h1", Type: "host", Attributes: []model.KeyValue{
					{Key: "a", Value: model.StringValue("old-a")},
				}},
			}},
			check: func(t *testing.T, r Result) {
				values := r.EntitiesChanged[0].Values
				if len(values) != 2 {
					t.Fatalf("values = %+v", values)
				}
				if valueStr(values[0].Before) != "old-a" || valueStr(values[0].After) != "new-a" {
					t.Fatalf("values[0] = %s -> %s", valueStr(values[0].Before), valueStr(values[0].After))
				}
				if !values[1].BeforeKnown {
					t.Fatal("values[1].BeforeKnown = false want true")
				}
				if values[1].Before != nil || valueStr(values[1].After) != "new-b" {
					t.Fatalf("values[1] = %s -> %s want <nil> -> new-b", valueStr(values[1].Before), valueStr(values[1].After))
				}
			},
		},
		{
			name:   "missing before state yields nil before",
			reader: &fakeReader{entities: map[model.EntityID]model.Entity{}},
			check: func(t *testing.T, r Result) {
				values := r.EntitiesChanged[0].Values
				if len(values) != 2 {
					t.Fatalf("values = %+v", values)
				}
				for i, v := range values {
					if v.Before != nil {
						t.Fatalf("values[%d].Before = %s want <nil>", i, valueStr(v.Before))
					}
					if v.BeforeKnown {
						t.Fatalf("values[%d].BeforeKnown = true want false", i)
					}
					if v.After == nil {
						t.Fatalf("values[%d].After = <nil>", i)
					}
				}
			},
		},
		{
			name:    "reader error is wrapped",
			reader:  &fakeReader{err: sentinel},
			wantErr: sentinel,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Fold(entries(newState()), Filter{}, 0)
			err := FillValues(context.Background(), tt.reader, &r)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("FillValues error = %v want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FillValues: %v", err)
			}
			if len(tt.reader.ids) != 1 || tt.reader.ids[0] != "h1" {
				t.Fatalf("reader ids = %+v", tt.reader.ids)
			}
			if len(tt.reader.seqs) != 1 || tt.reader.seqs[0] != r.EntitiesChanged[0].FirstSeq {
				t.Fatalf("reader seqs = %+v want FirstSeq %d", tt.reader.seqs, r.EntitiesChanged[0].FirstSeq)
			}
			tt.check(t, r)
		})
	}
}

func TestEvents(t *testing.T) {
	evs := []model.Event{
		entityEvent(model.EntityCreated, "h1"),
		entityEvent(model.EntityDeleted, "h2"),
		entityEvent(model.EntityUnchanged, "h3"),
	}
	got := Events(entries(evs))
	if len(got) != len(evs) {
		t.Fatalf("events = %+v", got)
	}
	for i := range evs {
		if got[i].Entity == nil || got[i].Entity.ChangeType != evs[i].Entity.ChangeType ||
			got[i].Entity.Entity.ID != evs[i].Entity.Entity.ID {
			t.Fatalf("events[%d] = %+v want %+v", i, got[i], evs[i])
		}
	}
}
