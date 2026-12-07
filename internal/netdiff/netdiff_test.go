package netdiff

import (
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
			tt.check(t, Fold(tt.evs, tt.f, tt.limit))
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
