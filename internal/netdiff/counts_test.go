package netdiff

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/store"
)

var countBase = time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)

type entityOpt func(*model.EntityEvent)

func withScope(scope string) entityOpt {
	return func(e *model.EntityEvent) { e.Scope = scope }
}

func withDeleteSource(ds model.DeleteSource) entityOpt {
	return func(e *model.EntityEvent) { e.DeleteSource = ds }
}

func withIdentity(key, value string) entityOpt {
	return func(e *model.EntityEvent) {
		e.Entity.Identity = []model.KeyValue{{Key: key, Value: model.StringValue(value)}}
	}
}

func withEntityType(typ string) entityOpt {
	return func(e *model.EntityEvent) { e.Entity.Type = typ }
}

func countEntity(ct model.ChangeType, at time.Time, id model.EntityID, opts ...entityOpt) model.Event {
	ee := &model.EntityEvent{ChangeType: ct, Entity: model.Entity{ID: id, Type: "host"}, EventTime: at}
	for _, opt := range opts {
		opt(ee)
	}
	return model.Event{Entity: ee}
}

func countRelation(ct model.ChangeType, at time.Time, relType, scope string) model.Event {
	re := &model.RelationEvent{
		ChangeType: ct,
		Relation:   model.Relation{ID: "r1", Type: relType, From: "a", To: "b"},
		EventTime:  at,
		Scope:      scope,
	}
	return model.Event{Relation: re}
}

type countReader struct {
	evs []model.Event
}

func (r *countReader) ScanTimeIndex(ctx context.Context, start, end time.Time, _ bool, fn func(store.TimeIndexEntry) error) error {
	for i, ev := range r.evs {
		if err := ctx.Err(); err != nil {
			return err
		}
		at, _ := ev.Times()
		if at.Before(start) || !at.Before(end) {
			continue
		}
		ct := model.EntityUnchanged
		switch {
		case ev.Entity != nil:
			ct = ev.Entity.ChangeType
		case ev.Relation != nil:
			ct = ev.Relation.ChangeType
		}
		if err := fn(store.TimeIndexEntry{Seq: uint64(i), ChangeType: ct, Tagged: true}); err != nil {
			return err
		}
	}
	return nil
}

func (r *countReader) Resolve(seq uint64) (model.Event, bool, error) {
	if seq >= uint64(len(r.evs)) {
		return model.Event{}, false, nil
	}
	return r.evs[seq], true, nil
}

func runCount(t *testing.T, evs []model.Event, p CountParams) CountResult {
	t.Helper()
	res, err := Count(context.Background(), &countReader{evs: evs}, p)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	return res
}

func TestCountBucketBoundaries(t *testing.T) {
	from := countBase
	to := from.Add(2 * time.Hour)
	evs := []model.Event{
		countEntity(model.EntityCreated, from, "e1"),
		countEntity(model.EntityCreated, from.Add(time.Hour), "e2"),
		countEntity(model.EntityCreated, to, "e3"),
	}
	res := runCount(t, evs, CountParams{From: from, To: to, Step: time.Hour})
	if len(res.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(res.Buckets))
	}
	if got := res.Buckets[0].EntitiesCreated; got != 1 {
		t.Errorf("bucket 0 created = %d, want 1 (event at From included)", got)
	}
	if got := res.Buckets[1].EntitiesCreated; got != 1 {
		t.Errorf("bucket 1 created = %d, want 1 (event at bucket start)", got)
	}
	if got := res.Totals.EntitiesCreated; got != 2 {
		t.Errorf("total created = %d, want 2 (event at To excluded)", got)
	}
}

func TestCountChangeTypes(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityCreated, from.Add(m), "e1"),
		countEntity(model.EntityDeleted, from.Add(2*m), "e2"),
		countEntity(model.EntityAttributeUpdated, from.Add(3*m), "e1"),
		countEntity(model.EntityStateChanged, from.Add(4*m), "e1"),
		countRelation(model.RelationAdded, from.Add(5*m), "dep", ""),
		countRelation(model.RelationRemoved, from.Add(6*m), "dep", ""),
		countRelation(model.RelationAttributeChanged, from.Add(7*m), "dep", ""),
	}
	want := CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1, EntitiesChanged: 2, RelationsAdded: 1, RelationsRemoved: 1, RelationsChanged: 1}
	res := runCount(t, evs, CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour})
	if res.Totals != want {
		t.Fatalf("totals = %+v, want %+v", res.Totals, want)
	}
	if res.Buckets[0].CountTotals != want {
		t.Errorf("bucket 0 = %+v, want %+v", res.Buckets[0].CountTotals, want)
	}
	if got := res.Totals.Events(); got != 7 {
		t.Errorf("Events() = %d, want 7", got)
	}
}

func TestCountHeartbeatNotCounted(t *testing.T) {
	from := countBase
	evs := []model.Event{countEntity(model.EntityUnchanged, from.Add(time.Minute), "e1")}
	res := runCount(t, evs, CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour})
	if res.Totals.Events() != 0 {
		t.Errorf("totals = %+v, want all zero", res.Totals)
	}
	if res.Buckets[0].CountTotals != (CountTotals{}) {
		t.Errorf("bucket 0 = %+v, want all zero", res.Buckets[0].CountTotals)
	}
}

func TestCountRecreated(t *testing.T) {
	from := countBase
	m := time.Minute
	tests := []struct {
		name          string
		evs           []model.Event
		want          CountTotals
		wantRecreated []int
	}{
		{
			name: "delete then create same identity",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(2*m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1, EntitiesRecreated: 1},
			wantRecreated: []int{1},
		},
		{
			name: "delete then create same id without identity",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(m), "e1"),
				countEntity(model.EntityCreated, from.Add(2*m), "e1"),
			},
			want:          CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1, EntitiesRecreated: 1},
			wantRecreated: []int{1},
		},
		{
			name: "create then delete",
			evs: []model.Event{
				countEntity(model.EntityCreated, from.Add(m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityDeleted, from.Add(2*m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1},
			wantRecreated: []int{0},
		},
		{
			name: "delete before window then create inside",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(-m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 1},
			wantRecreated: []int{0},
		},
		{
			name: "two cycles count twice",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(2*m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityDeleted, from.Add(3*m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(4*m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 2, EntitiesDeleted: 2, EntitiesRecreated: 2},
			wantRecreated: []int{2},
		},
		{
			name: "created twice after one delete counts once",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(2*m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(3*m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 2, EntitiesDeleted: 1, EntitiesRecreated: 1},
			wantRecreated: []int{1},
		},
		{
			name: "different identity",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(2*m), "e1", withIdentity("name", "b")),
			},
			want:          CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1},
			wantRecreated: []int{0},
		},
		{
			name: "recreated lands in the create bucket",
			evs: []model.Event{
				countEntity(model.EntityDeleted, from.Add(10*m), "e1", withIdentity("name", "a")),
				countEntity(model.EntityCreated, from.Add(70*m), "e1", withIdentity("name", "a")),
			},
			want:          CountTotals{EntitiesCreated: 1, EntitiesDeleted: 1, EntitiesRecreated: 1},
			wantRecreated: []int{0, 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := runCount(t, tc.evs, CountParams{From: from, To: from.Add(2 * time.Hour), Step: time.Hour})
			if res.Totals != tc.want {
				t.Fatalf("totals = %+v, want %+v", res.Totals, tc.want)
			}
			if len(res.Buckets) < len(tc.wantRecreated) {
				t.Fatalf("buckets = %d, want at least %d", len(res.Buckets), len(tc.wantRecreated))
			}
			for i, want := range tc.wantRecreated {
				if got := res.Buckets[i].EntitiesRecreated; got != want {
					t.Errorf("bucket %d recreated = %d, want %d", i, got, want)
				}
			}
		})
	}
}

func TestCountScopeFilter(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityCreated, from.Add(m), "e1", withScope("a")),
		countEntity(model.EntityCreated, from.Add(2*m), "e2", withScope("b")),
		countRelation(model.RelationAdded, from.Add(3*m), "dep", "a"),
		countRelation(model.RelationAdded, from.Add(4*m), "dep", "b"),
	}
	res := runCount(t, evs, CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour, Scope: "a"})
	want := CountTotals{EntitiesCreated: 1, RelationsAdded: 1}
	if res.Totals != want {
		t.Errorf("totals = %+v, want %+v", res.Totals, want)
	}
	if len(res.Scopes) != 0 {
		t.Errorf("scopes = %v, want none without GroupByScope", res.Scopes)
	}
}

func TestCountTypeFilters(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityCreated, from.Add(m), "e1", withEntityType("host")),
		countEntity(model.EntityCreated, from.Add(2*m), "e2", withEntityType("server")),
		countRelation(model.RelationAdded, from.Add(3*m), "dep", ""),
		countRelation(model.RelationAdded, from.Add(4*m), "runs", ""),
	}
	base := CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour}

	res := runCount(t, evs, base)
	if got := res.Totals.EntitiesCreated; got != 2 {
		t.Errorf("no filter: created = %d, want 2", got)
	}
	if got := res.Totals.RelationsAdded; got != 2 {
		t.Errorf("no filter: relations added = %d, want 2", got)
	}

	ep := base
	ep.EntityType = "host"
	res = runCount(t, evs, ep)
	if got := res.Totals.EntitiesCreated; got != 1 {
		t.Errorf("EntityType filter: created = %d, want 1 (only host)", got)
	}
	if got := res.Totals.RelationsAdded; got != 2 {
		t.Errorf("EntityType filter: relations added = %d, want 2 (unaffected)", got)
	}

	rp := base
	rp.RelationType = "dep"
	res = runCount(t, evs, rp)
	if got := res.Totals.EntitiesCreated; got != 2 {
		t.Errorf("RelationType filter: created = %d, want 2 (unaffected)", got)
	}
	if got := res.Totals.RelationsAdded; got != 1 {
		t.Errorf("RelationType filter: relations added = %d, want 1 (only dep)", got)
	}
}

func TestCountRecreatedScopeFilter(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityDeleted, from.Add(m), "e1", withScope("a"), withIdentity("name", "x")),
		countEntity(model.EntityCreated, from.Add(2*m), "e1", withScope("b"), withIdentity("name", "x")),
	}
	p := CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour, Scope: "b"}
	res := runCount(t, evs, p)
	want := CountTotals{EntitiesCreated: 1}
	if res.Totals != want {
		t.Errorf("totals = %+v, want %+v (delete in another scope ignored)", res.Totals, want)
	}
}

func TestCountGroupByScope(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityCreated, from.Add(m), "e1", withScope("b")),
		countEntity(model.EntityCreated, from.Add(2*m), "e2", withScope("b")),
		countEntity(model.EntityCreated, from.Add(3*m), "e3", withScope("a")),
		countEntity(model.EntityCreated, from.Add(4*m), "e4"),
	}
	p := CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour, GroupByScope: true}
	res := runCount(t, evs, p)
	wantOrder := []string{"b", "", "a"}
	if len(res.Scopes) != len(wantOrder) {
		t.Fatalf("scopes = %v, want order %v", res.Scopes, wantOrder)
	}
	for i, scope := range wantOrder {
		if res.Scopes[i].Scope != scope {
			t.Errorf("scopes[%d] = %q, want %q", i, res.Scopes[i].Scope, scope)
		}
	}
	if res.ScopesTruncated {
		t.Error("ScopesTruncated = true, want false")
	}
	if got := res.Scopes[0].EntitiesCreated; got != 2 {
		t.Errorf("scope b created = %d, want 2", got)
	}
	if got := res.Scopes[1].EntitiesCreated; got != 1 {
		t.Errorf("empty scope created = %d, want 1", got)
	}
	if got := res.Scopes[2].EntitiesCreated; got != 1 {
		t.Errorf("scope a created = %d, want 1", got)
	}
}

func TestCountGroupByScopeCap(t *testing.T) {
	from := countBase
	var evs []model.Event
	for i := 0; i <= MaxCountScopes; i++ {
		scope := fmt.Sprintf("scope-%03d", i)
		at := from.Add(time.Duration(i) * time.Second)
		evs = append(evs, countEntity(model.EntityCreated, at, model.EntityID(fmt.Sprintf("e%d", i)), withScope(scope)))
	}
	p := CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour, GroupByScope: true}
	res := runCount(t, evs, p)
	if len(res.Scopes) != MaxCountScopes {
		t.Fatalf("scopes = %d, want %d", len(res.Scopes), MaxCountScopes)
	}
	if !res.ScopesTruncated {
		t.Error("ScopesTruncated = false, want true")
	}
	if got := res.Totals.EntitiesCreated; got != MaxCountScopes+1 {
		t.Errorf("total created = %d, want %d", got, MaxCountScopes+1)
	}
}

func TestCountDeleteSources(t *testing.T) {
	from := countBase
	m := time.Minute
	evs := []model.Event{
		countEntity(model.EntityDeleted, from.Add(m), "e1", withDeleteSource(model.DeleteSourceProducer)),
		countEntity(model.EntityDeleted, from.Add(2*m), "e2", withDeleteSource(model.DeleteSourceLivenessExpiry)),
		countEntity(model.EntityDeleted, from.Add(3*m), "e3", withDeleteSource(model.DeleteSourceCascade)),
		countEntity(model.EntityDeleted, from.Add(4*m), "e4"),
		countEntity(model.EntityDeleted, from.Add(5*m), "e5", withDeleteSource("weird")),
	}
	p := CountParams{From: from, To: from.Add(time.Hour), Step: time.Hour}
	res := runCount(t, evs, p)
	wantSources := []string{"producer", "liveness_expiry", "cascade", "other"}
	wantCounts := []int{1, 1, 1, 2}
	if len(res.DeleteSources) != 4 {
		t.Fatalf("delete sources = %d, want 4", len(res.DeleteSources))
	}
	for i := range wantSources {
		ds := res.DeleteSources[i]
		if ds.Source != wantSources[i] || ds.Count != wantCounts[i] {
			t.Errorf("delete source %d = {%s %d}, want {%s %d}", i, ds.Source, ds.Count, wantSources[i], wantCounts[i])
		}
	}

	empty := runCount(t, nil, p)
	if len(empty.DeleteSources) != 4 {
		t.Fatalf("delete sources with no events = %d, want 4", len(empty.DeleteSources))
	}
	for i, ds := range empty.DeleteSources {
		if ds.Source != wantSources[i] || ds.Count != 0 {
			t.Errorf("delete source %d = {%s %d}, want {%s 0}", i, ds.Source, ds.Count, wantSources[i])
		}
	}
}

func TestCountParamsValidate(t *testing.T) {
	from := countBase
	tests := []struct {
		name     string
		p        CountParams
		wantErr  string
		anyError bool
	}{
		{name: "ok", p: CountParams{From: from, To: from.Add(time.Hour), Step: time.Minute}},
		{name: "step 1m accepted", p: CountParams{From: from, To: from.Add(2 * time.Minute), Step: time.Minute}},
		{name: "1000 buckets accepted", p: CountParams{From: from, To: from.Add(1000 * time.Minute), Step: time.Minute}},
		{name: "to before from", p: CountParams{From: from, To: from.Add(-time.Minute), Step: time.Minute}, wantErr: "after"},
		{name: "step 59s rejected", p: CountParams{From: from, To: from.Add(time.Hour), Step: 59 * time.Second}, wantErr: "step"},
		{name: "step zero", p: CountParams{From: from, To: from.Add(time.Hour), Step: 0}, wantErr: "step"},
		{name: "1001 buckets rejected", p: CountParams{From: from, To: from.Add(1001 * time.Minute), Step: time.Minute}, wantErr: "buckets"},
		{name: "before epoch", p: CountParams{From: time.Date(1969, 12, 31, 0, 0, 0, 0, time.UTC), To: from, Step: time.Minute}, anyError: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.p.Validate()
			switch {
			case tc.anyError:
				if err == nil {
					t.Fatal("Validate = nil, want error")
				}
			case tc.wantErr == "":
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
			case err == nil:
				t.Fatalf("Validate = nil, want error containing %q", tc.wantErr)
			case !strings.Contains(err.Error(), tc.wantErr):
				t.Errorf("Validate = %q, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestCountValidatesParams(t *testing.T) {
	p := CountParams{From: countBase, To: countBase.Add(time.Hour), Step: 30 * time.Second}
	if _, err := Count(context.Background(), &countReader{}, p); err == nil {
		t.Fatal("Count with invalid step = nil error, want Validate error")
	}
}

func TestCountLastBucketEndClipped(t *testing.T) {
	from := countBase
	p := CountParams{From: from, To: from.Add(90 * time.Minute), Step: time.Hour}
	res := runCount(t, nil, p)
	if len(res.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(res.Buckets))
	}
	if !res.Buckets[0].End.Equal(from.Add(time.Hour)) {
		t.Errorf("bucket 0 end = %v, want %v", res.Buckets[0].End, from.Add(time.Hour))
	}
	if !res.Buckets[1].End.Equal(from.Add(90 * time.Minute)) {
		t.Errorf("bucket 1 end = %v, want %v (clipped to To)", res.Buckets[1].End, from.Add(90*time.Minute))
	}
}

func TestCountZeroFilledBuckets(t *testing.T) {
	from := countBase
	evs := []model.Event{countEntity(model.EntityCreated, from.Add(90*time.Minute), "e1")}
	p := CountParams{From: from, To: from.Add(3 * time.Hour), Step: time.Hour}
	res := runCount(t, evs, p)
	if len(res.Buckets) != 3 {
		t.Fatalf("buckets = %d, want 3", len(res.Buckets))
	}
	for i, b := range res.Buckets {
		want := CountTotals{}
		if i == 1 {
			want.EntitiesCreated = 1
		}
		if b.CountTotals != want {
			t.Errorf("bucket %d = %+v, want %+v", i, b.CountTotals, want)
		}
	}
}

func TestCountContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	evs := []model.Event{countEntity(model.EntityCreated, countBase.Add(time.Minute), "e1")}
	p := CountParams{From: countBase, To: countBase.Add(time.Hour), Step: time.Hour}
	if _, err := Count(ctx, &countReader{evs: evs}, p); err == nil {
		t.Fatal("Count with canceled context = nil error, want error")
	}
}

func BenchmarkCount(b *testing.B) {
	from := countBase
	const n = 300000
	span := 24 * time.Hour
	scopes := make([]string, 20)
	for i := range scopes {
		scopes[i] = fmt.Sprintf("scope-%02d", i)
	}
	evs := make([]model.Event, 0, n)
	for i := 0; i < n; i++ {
		at := from.Add(span * time.Duration(i) / n)
		scope := scopes[i%len(scopes)]
		id := model.EntityID(fmt.Sprintf("e%d", i))
		var ev model.Event
		switch i % 8 {
		case 0:
			ev = countEntity(model.EntityCreated, at, id, withScope(scope))
		case 1:
			ev = countEntity(model.EntityDeleted, at, id, withScope(scope), withDeleteSource(model.DeleteSourceProducer))
		case 2:
			ev = countEntity(model.EntityAttributeUpdated, at, id, withScope(scope))
		case 3:
			ev = countEntity(model.EntityStateChanged, at, id, withScope(scope))
		case 4:
			ev = countRelation(model.RelationAdded, at, "dep", scope)
		case 5:
			ev = countRelation(model.RelationRemoved, at, "dep", scope)
		case 6:
			ev = countRelation(model.RelationAttributeChanged, at, "dep", scope)
		default:
			ev = countEntity(model.EntityUnchanged, at, id, withScope(scope))
		}
		evs = append(evs, ev)
	}
	r := &countReader{evs: evs}
	p := CountParams{From: from, To: from.Add(span), Step: 30 * time.Minute, GroupByScope: true}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := Count(context.Background(), r, p); err != nil {
			b.Fatal(err)
		}
	}
}
