package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func ccE(ct model.ChangeType, e model.Entity, at time.Time, scope string, keys ...string) model.Event {
	return model.Event{
		Entity: &model.EntityEvent{
			EventID:       fmt.Sprintf("e-%s-%d", e.ID, at.Unix()),
			ChangeType:    ct,
			Entity:        e,
			EventTime:     at,
			RecordedAt:    at,
			SchemaVersion: "1.0",
			Scope:         scope,
			ChangedKeys:   keys,
		},
	}
}

func ccR(ct model.ChangeType, rel model.Relation, at time.Time, scope string) model.Event {
	return model.Event{
		Relation: &model.RelationEvent{
			EventID:       fmt.Sprintf("r-%s-%d", rel.ID, at.Unix()),
			ChangeType:    ct,
			Relation:      rel,
			EventTime:     at,
			RecordedAt:    at,
			SchemaVersion: "1.0",
			Scope:         scope,
		},
	}
}

func TestChangeCounts(t *testing.T) {
	g, _ := newFixture()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	stable, goner, mutant := host("E_STABLE", "stable"), host("E_GONE", "gone"), host("E_MUT", "mutant")
	rel := model.Relation{ID: "R_NEW", Type: "runs_on", From: stable.ID, To: mutant.ID, Structural: true}
	st := &fakeStore{byTime: []model.Event{
		ccE(model.EntityCreated, stable, t0, "collector-a"),
		// heartbeat: excluded from every count
		ccE(model.EntityUnchanged, host("E_HB", "hb"), t0.Add(5*time.Minute), "collector-a"),
		ccE(model.EntityDeleted, goner, t0.Add(10*time.Minute), "collector-a"),
		ccE(model.EntityStateChanged, mutant, t0.Add(70*time.Minute), "collector-a", "status"),
		ccR(model.RelationAdded, rel, t0.Add(80*time.Minute), "collector-a"),
	}}
	s := New(g, st)
	now := t0.Add(2 * time.Hour)
	s.now = func() time.Time { return now }
	ctx := context.Background()

	_, out, err := s.changeCounts(ctx, nil, ChangeCountsInput{
		From: t0.Format(time.RFC3339),
		To:   now.Format(time.RFC3339),
		Step: "1h",
	})
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}
	if len(out.Buckets) != 2 {
		t.Fatalf("want 2 buckets, got %d", len(out.Buckets))
	}
	b0, b1 := out.Buckets[0], out.Buckets[1]
	if b0.EntitiesCreated != 1 || b0.EntitiesDeleted != 1 || b0.EntitiesChanged != 0 || b0.EntitiesRecreated != 0 {
		t.Errorf("bucket 0 totals = %+v", b0.ChangeCountTotals)
	}
	if b0.RelationsAdded != 0 {
		t.Errorf("bucket 0 relations_added = %d, want 0", b0.RelationsAdded)
	}
	if b1.EntitiesChanged != 1 || b1.RelationsAdded != 1 {
		t.Errorf("bucket 1 totals = %+v", b1.ChangeCountTotals)
	}
	want := ChangeCountTotals{EntitiesCreated: 1, EntitiesDeleted: 1, EntitiesChanged: 1, RelationsAdded: 1}
	if out.Totals != want {
		t.Errorf("totals = %+v, want %+v", out.Totals, want)
	}
	if len(out.DeleteSources) != 4 {
		t.Errorf("want 4 delete sources, got %d", len(out.DeleteSources))
	}
	var dels int
	for _, d := range out.DeleteSources {
		dels += d.Count
	}
	if dels != out.Totals.EntitiesDeleted {
		t.Errorf("delete sources sum to %d, want %d", dels, out.Totals.EntitiesDeleted)
	}
	if out.ScopesTruncated {
		t.Errorf("scopes_truncated set without group_by_scope")
	}
	if out.Covered != "" {
		t.Errorf("unexpected covered: %q", out.Covered)
	}
	if got, perr := time.ParseDuration(out.Step); perr != nil || got != time.Hour {
		t.Errorf("step = %q (%v)", out.Step, perr)
	}

	// to defaults to now
	_, out, err = s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), Step: "1h"})
	if err != nil {
		t.Fatalf("changeCounts default to: %v", err)
	}
	if got, err := time.Parse(time.RFC3339, out.To); err != nil || !got.Equal(now) {
		t.Errorf("default to = %q (%v), want %v", out.To, err, now)
	}
}

func TestChangeCountsFilters(t *testing.T) {
	g, _ := newFixture()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	a, b := host("E_A", "a"), host("E_B", "b")
	runs := model.Relation{ID: "R_RUNS", Type: "runs_on", From: a.ID, To: b.ID, Structural: true}
	conn := model.Relation{ID: "R_CONN", Type: "connected_to", From: a.ID, To: b.ID}
	st := &fakeStore{byTime: []model.Event{
		ccE(model.EntityCreated, a, t0, "collector-a"),
		ccE(model.EntityCreated, b, t0.Add(time.Minute), "collector-b"),
		ccR(model.RelationAdded, runs, t0.Add(2*time.Minute), "collector-a"),
		ccR(model.RelationAdded, conn, t0.Add(3*time.Minute), "collector-b"),
	}}
	s := New(g, st)
	s.now = func() time.Time { return t0.Add(time.Hour) }
	ctx := context.Background()

	mkIn := func(f func(*ChangeCountsInput)) ChangeCountsInput {
		in := ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(time.Hour).Format(time.RFC3339), Step: "1h"}
		f(&in)
		return in
	}
	count := func(in ChangeCountsInput) ChangeCountTotals {
		_, out, err := s.changeCounts(ctx, nil, in)
		if err != nil {
			t.Fatalf("changeCounts: %v", err)
		}
		return out.Totals
	}

	if got := count(mkIn(func(*ChangeCountsInput) {})); got != (ChangeCountTotals{EntitiesCreated: 2, RelationsAdded: 2}) {
		t.Errorf("unfiltered = %+v", got)
	}
	if got := count(mkIn(func(in *ChangeCountsInput) { in.EntityType = "host" })); got != (ChangeCountTotals{EntitiesCreated: 2, RelationsAdded: 2}) {
		t.Errorf("entity_type=host: %+v", got)
	}
	// entity_type filters entity events only; relation events still counted
	if got := count(mkIn(func(in *ChangeCountsInput) { in.EntityType = "nope" })); got != (ChangeCountTotals{RelationsAdded: 2}) {
		t.Errorf("entity_type=nope: %+v", got)
	}
	// relation_type filters relation events only
	if got := count(mkIn(func(in *ChangeCountsInput) { in.RelationType = "runs_on" })); got != (ChangeCountTotals{EntitiesCreated: 2, RelationsAdded: 1}) {
		t.Errorf("relation_type=runs_on: %+v", got)
	}
	// scope is an exact match
	if got := count(mkIn(func(in *ChangeCountsInput) { in.Scope = "collector-a" })); got != (ChangeCountTotals{EntitiesCreated: 1, RelationsAdded: 1}) {
		t.Errorf("scope=collector-a: %+v", got)
	}
}

func TestChangeCountsGroupByScope(t *testing.T) {
	g, _ := newFixture()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	a, b := host("E_A", "a"), host("E_B", "b")
	st := &fakeStore{byTime: []model.Event{
		ccE(model.EntityCreated, a, t0, "collector-a"),
		ccE(model.EntityCreated, b, t0.Add(time.Minute), "collector-b"),
		ccE(model.EntityDeleted, b, t0.Add(2*time.Minute), "collector-b"),
	}}
	s := New(g, st)
	s.now = func() time.Time { return t0.Add(time.Hour) }
	ctx := context.Background()
	in := ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(time.Hour).Format(time.RFC3339), Step: "1h", GroupByScope: true}

	_, out, err := s.changeCounts(ctx, nil, in)
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}
	if len(out.Scopes) != 2 {
		t.Fatalf("want 2 scopes, got %d", len(out.Scopes))
	}
	byScope := map[string]ChangeCountTotals{}
	for _, sc := range out.Scopes {
		byScope[sc.Scope] = sc.Totals
	}
	if byScope["collector-a"] != (ChangeCountTotals{EntitiesCreated: 1}) {
		t.Errorf("collector-a = %+v", byScope["collector-a"])
	}
	if byScope["collector-b"] != (ChangeCountTotals{EntitiesCreated: 1, EntitiesDeleted: 1}) {
		t.Errorf("collector-b = %+v", byScope["collector-b"])
	}
	if out.Totals != (ChangeCountTotals{EntitiesCreated: 2, EntitiesDeleted: 1}) {
		t.Errorf("totals = %+v", out.Totals)
	}
	if out.ScopesTruncated {
		t.Errorf("scopes_truncated set with 2 scopes")
	}

	// without group_by_scope the scopes list is omitted
	_, out, err = s.changeCounts(ctx, nil, ChangeCountsInput{From: in.From, To: in.To, Step: "1h"})
	if err != nil {
		t.Fatalf("changeCounts without grouping: %v", err)
	}
	if out.Scopes != nil {
		t.Errorf("scopes emitted without group_by_scope: %+v", out.Scopes)
	}
}

func TestChangeCountsRecreated(t *testing.T) {
	g, _ := newFixture()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	flip := host("E_FLIP", "flip")
	st := &fakeStore{byTime: []model.Event{
		ccE(model.EntityCreated, flip, t0, "collector-a"),
		ccE(model.EntityDeleted, flip, t0.Add(10*time.Minute), "collector-a"),
		ccE(model.EntityCreated, flip, t0.Add(20*time.Minute), "collector-a"),
	}}
	s := New(g, st)
	s.now = func() time.Time { return t0.Add(time.Hour) }
	ctx := context.Background()

	_, out, err := s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(time.Hour).Format(time.RFC3339), Step: "1h"})
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}
	want := ChangeCountTotals{EntitiesCreated: 2, EntitiesDeleted: 1, EntitiesRecreated: 1}
	if out.Totals != want {
		t.Errorf("totals = %+v, want %+v", out.Totals, want)
	}
	if out.Totals.EntitiesRecreated > out.Totals.EntitiesCreated {
		t.Errorf("recreated (%d) exceeds created (%d); it must be a subset", out.Totals.EntitiesRecreated, out.Totals.EntitiesCreated)
	}
}

func TestChangeCountsBounds(t *testing.T) {
	s := newTestServer()
	ctx := context.Background()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)

	_, _, err := s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(2 * time.Hour).Format(time.RFC3339), Step: "30s"})
	if err == nil || !strings.Contains(err.Error(), "step") {
		t.Errorf("step below 1m: err = %v", err)
	}

	_, _, err = s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(24 * time.Hour).Format(time.RFC3339), Step: "1m"})
	if err == nil || !strings.Contains(err.Error(), "bucket") {
		t.Errorf("window spanning 1440 buckets: err = %v", err)
	}

	_, _, err = s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), To: t0.Add(-time.Hour).Format(time.RFC3339), Step: "1h"})
	if err == nil || !strings.Contains(err.Error(), "to") {
		t.Errorf("to before from: err = %v", err)
	}
}

func TestChangeCountsCovered(t *testing.T) {
	g, _ := newFixture()
	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	st := &fakeStore{byTime: []model.Event{
		ccE(model.EntityCreated, host("E_LATE", "late"), t0.Add(90*time.Minute), "collector-a"),
	}}
	st.horizon = t0.Add(30 * time.Minute)
	s := New(g, st)
	now := t0.Add(2 * time.Hour)
	s.now = func() time.Time { return now }
	ctx := context.Background()

	_, out, err := s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Format(time.RFC3339), To: now.Format(time.RFC3339), Step: "1h"})
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}
	if !strings.Contains(out.Covered, "RETENTION") {
		t.Errorf("covered = %q, want a RETENTION warning", out.Covered)
	}

	_, out, err = s.changeCounts(ctx, nil, ChangeCountsInput{From: t0.Add(time.Hour).Format(time.RFC3339), To: now.Format(time.RFC3339), Step: "1h"})
	if err != nil {
		t.Fatalf("changeCounts within horizon: %v", err)
	}
	if strings.Contains(out.Covered, "RETENTION") {
		t.Errorf("window within the horizon warned anyway: %q", out.Covered)
	}
}

func TestChangeCountsFromRequired(t *testing.T) {
	s := newTestServer()
	_, _, err := s.changeCounts(context.Background(), nil, ChangeCountsInput{Step: "1h"})
	if err == nil || err.Error() != "from is required: give an RFC 3339 instant" {
		t.Fatalf("err = %v, want the from-required message", err)
	}
}
