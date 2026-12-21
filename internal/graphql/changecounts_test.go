package graphql_test

import (
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

const changeCountsQuery = `
query($from: String!, $to: String, $step: String!, $scope: String, $entityType: String, $relationType: String, $groupByScope: Boolean) {
  changeCounts(from: $from, to: $to, step: $step, scope: $scope, entityType: $entityType, relationType: $relationType, groupByScope: $groupByScope) {
    from
    to
    step
    covered
    scopesTruncated
    buckets {
      start
      end
      entitiesCreated
      entitiesDeleted
      entitiesChanged
      entitiesRecreated
      relationsAdded
      relationsRemoved
      relationsChanged
    }
    totals {
      entitiesCreated
      entitiesDeleted
      entitiesChanged
      entitiesRecreated
      relationsAdded
      relationsRemoved
      relationsChanged
    }
    deleteSources {
      source
      count
    }
    scopes {
      scope
      totals {
        entitiesCreated
        relationsAdded
      }
    }
  }
}
`

type CCTotals struct {
	EntitiesCreated   int
	EntitiesDeleted   int
	EntitiesChanged   int
	EntitiesRecreated int
	RelationsAdded    int
	RelationsRemoved  int
	RelationsChanged  int
}

type ccBucket struct {
	Start             string
	End               string
	EntitiesCreated   int
	EntitiesDeleted   int
	EntitiesChanged   int
	EntitiesRecreated int
	RelationsAdded    int
	RelationsRemoved  int
	RelationsChanged  int
}

func (b ccBucket) totals() CCTotals {
	return CCTotals{b.EntitiesCreated, b.EntitiesDeleted, b.EntitiesChanged, b.EntitiesRecreated, b.RelationsAdded, b.RelationsRemoved, b.RelationsChanged}
}

type changeCountsResp struct {
	ChangeCounts struct {
		From            string
		To              string
		Step            string
		Covered         *string
		ScopesTruncated bool
		Buckets         []ccBucket
		Totals          CCTotals
		DeleteSources   []struct {
			Source string
			Count  int
		}
		Scopes []struct {
			Scope  string
			Totals struct {
				EntitiesCreated int
				RelationsAdded  int
			}
		}
	}
}

func postCounts(t *testing.T, c *client.Client, from, to, step string, extra ...client.Option) (changeCountsResp, error) {
	t.Helper()
	var resp changeCountsResp
	opts := append([]client.Option{
		client.Var("from", from),
		client.Var("to", to),
		client.Var("step", step),
	}, extra...)
	err := c.Post(changeCountsQuery, &resp, opts...)
	return resp, err
}

func bucketStartingAt(buckets []ccBucket, start time.Time) ccBucket {
	want := start.Format(time.RFC3339Nano)
	for _, b := range buckets {
		if b.Start == want {
			return b
		}
	}
	return ccBucket{Start: "missing", End: "missing"}
}

func TestChangeCountsTotalsAndBuckets(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	resp, err := postCounts(t, c,
		t0.Add(-time.Minute).Format(time.RFC3339),
		t0.Add(2*time.Minute).Format(time.RFC3339),
		"1m")
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}

	cc := resp.ChangeCounts
	tot := cc.Totals
	if tot.EntitiesCreated != 2 || tot.EntitiesChanged != 1 || tot.RelationsAdded != 1 {
		t.Fatalf("totals = %+v, want created=2 changed=1 relationsAdded=1", tot)
	}
	if tot.EntitiesDeleted != 0 || tot.EntitiesRecreated != 0 || tot.RelationsRemoved != 0 || tot.RelationsChanged != 0 {
		t.Fatalf("totals = %+v, want the remaining counters at zero", tot)
	}
	if cc.Covered != nil {
		t.Fatalf("covered = %q, want nil without a retention cut", *cc.Covered)
	}
	if len(cc.DeleteSources) != 4 {
		t.Fatalf("deleteSources has %d rows, want 4 (producer, liveness_expiry, cascade, other)", len(cc.DeleteSources))
	}

	b := bucketStartingAt(cc.Buckets, t0)
	if b.EntitiesCreated != 2 || b.RelationsAdded != 1 || b.EntitiesChanged != 0 {
		t.Fatalf("bucket at t0 = %+v, want created=2 relationsAdded=1 changed=0", b)
	}
	b = bucketStartingAt(cc.Buckets, t0.Add(time.Minute))
	if b.EntitiesChanged != 1 || b.EntitiesCreated != 0 {
		t.Fatalf("bucket at t0+1m = %+v, want changed=1 created=0", b)
	}
}

func TestChangeCountsScopeFilter(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	resp, err := postCounts(t, c,
		t0.Add(-time.Minute).Format(time.RFC3339),
		t0.Add(2*time.Minute).Format(time.RFC3339),
		"1m",
		client.Var("scope", "no-such-scope"))
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}

	cc := resp.ChangeCounts
	if cc.Totals != (CCTotals{}) {
		t.Fatalf("totals = %+v, want all zero for a non-matching scope", cc.Totals)
	}
	if len(cc.Buckets) == 0 {
		t.Fatal("buckets = [], want zero-filled buckets for the window")
	}
	for _, b := range cc.Buckets {
		if b.totals() != (CCTotals{}) {
			t.Fatalf("bucket %s..%s = %+v, want all zero", b.Start, b.End, b.totals())
		}
	}
}

func TestChangeCountsGroupByScope(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	resp, err := postCounts(t, c,
		t0.Add(-time.Minute).Format(time.RFC3339),
		t0.Add(2*time.Minute).Format(time.RFC3339),
		"1m",
		client.Var("groupByScope", true))
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}

	cc := resp.ChangeCounts
	if len(cc.Scopes) == 0 {
		t.Fatal("scopes = [], want at least one scope for a window with events")
	}
	var created, related int
	for _, sc := range cc.Scopes {
		created += sc.Totals.EntitiesCreated
		related += sc.Totals.RelationsAdded
	}
	if created != cc.Totals.EntitiesCreated || related != cc.Totals.RelationsAdded {
		t.Fatalf("scope sums created=%d relationsAdded=%d, want totals created=%d relationsAdded=%d",
			created, related, cc.Totals.EntitiesCreated, cc.Totals.RelationsAdded)
	}
}

func TestChangeCountsBounds(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	cases := []struct {
		name, from, to, step string
		wantIn               string
	}{
		{"step too small", t0.Add(-time.Minute).Format(time.RFC3339), t0.Format(time.RFC3339), "30s", ""},
		{"step not a duration", t0.Add(-time.Minute).Format(time.RFC3339), t0.Format(time.RFC3339), "soon", ""},
		{"too many buckets", t0.Format(time.RFC3339), t0.Add(1001 * time.Minute).Format(time.RFC3339), "1m", ""},
		{"to not after from", t0.Add(time.Minute).Format(time.RFC3339), t0.Format(time.RFC3339), "1m", "must be after from"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := postCounts(t, c, tc.from, tc.to, tc.step)
			if err == nil {
				t.Fatalf("changeCounts succeeded, want an error")
			}
			if tc.wantIn != "" && !strings.Contains(err.Error(), tc.wantIn) {
				t.Fatalf("error %q does not mention %q", err, tc.wantIn)
			}
		})
	}
}

func TestChangeCountsCoveredByRetention(t *testing.T) {
	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	old := model.Entity{ID: "E_OLD", Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "old")}}
	oldEvent := func(ct model.ChangeType, at time.Time) model.Event {
		return model.Event{Entity: &model.EntityEvent{EventID: "ev-" + at.Format("0405"), ChangeType: ct, Entity: old, EventTime: at, RecordedAt: at, SchemaVersion: "1.0"}}
	}
	if aerr := st.Append(oldEvent(model.EntityCreated, t0.Add(-5*time.Minute)), oldEvent(model.EntityDeleted, t0.Add(-4*time.Minute))); aerr != nil {
		t.Fatalf("append: %v", aerr)
	}
	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))
	if _, _, perr := st.PruneOlderThan(t0.Add(-30 * time.Second)); perr != nil {
		t.Fatalf("prune: %v", perr)
	}
	res := &resolvers.Resolver{Graph: g, Store: st, Engine: eng, Now: func() time.Time { return t0.Add(2 * time.Minute) }}
	s := &stack{res: res, engine: eng}
	c := s.client(t)

	resp, err := postCounts(t, c,
		t0.Add(-time.Minute).Format(time.RFC3339),
		t0.Add(2*time.Minute).Format(time.RFC3339),
		"1m")
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}
	if resp.ChangeCounts.Covered == nil {
		t.Fatal("covered = nil, want a retention warning for a window cut by retention")
	}
}

func TestChangeCountsEmptyWindow(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	resp, err := postCounts(t, c,
		t0.Add(-10*time.Minute).Format(time.RFC3339),
		t0.Add(-5*time.Minute).Format(time.RFC3339),
		"1m")
	if err != nil {
		t.Fatalf("changeCounts: %v", err)
	}

	cc := resp.ChangeCounts
	if cc.Totals != (CCTotals{}) {
		t.Fatalf("totals = %+v, want all zero for an empty window", cc.Totals)
	}
	if len(cc.Buckets) < 5 {
		t.Fatalf("buckets = %d, want at least 5 zero-filled buckets for a 5m window at 1m step", len(cc.Buckets))
	}
	for _, b := range cc.Buckets {
		if b.totals() != (CCTotals{}) {
			t.Fatalf("bucket %s..%s = %+v, want all zero", b.Start, b.End, b.totals())
		}
	}
}
