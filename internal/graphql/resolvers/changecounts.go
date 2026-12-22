package resolvers

import (
	"context"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/netdiff"
)

func (r *queryResolver) ChangeCounts(ctx context.Context, from string, to *string, step string, scope, entityType, relationType *string, groupByScope *bool) (*generated.ChangeCounts, error) {
	start, end, err := r.changeWindow(nil, &from, to)
	if err != nil {
		return nil, err
	}

	// changeWindow widens `to` by 1ns to include it; counting windows are [from, to).
	end = end.Add(-time.Nanosecond)

	d, err := netdiff.ParseStep(step)
	if err != nil {
		return nil, err
	}

	params := netdiff.CountParams{
		From:         start,
		To:           end,
		Step:         d,
		Scope:        graphDiffString(scope),
		EntityType:   graphDiffString(entityType),
		RelationType: graphDiffString(relationType),
		GroupByScope: groupByScope != nil && *groupByScope,
	}
	if verr := params.Validate(); verr != nil {
		return nil, verr
	}

	res, err := netdiff.Count(ctx, r.Store, params)
	if err != nil {
		return nil, err
	}

	out := &generated.ChangeCounts{
		From:            start.UTC().Format(time.RFC3339Nano),
		To:              end.UTC().Format(time.RFC3339Nano),
		Step:            step,
		Buckets:         []generated.ChangeCountBucket{},
		Totals:          changeCountTotals(res.Totals),
		DeleteSources:   []generated.DeleteSourceCount{},
		Scopes:          []generated.ScopeChangeCounts{},
		ScopesTruncated: res.ScopesTruncated,
	}
	if w := netdiff.HorizonWarning(r.Store.PruneHorizon(), start, end); w != "" {
		out.Covered = &w
	}
	for _, b := range res.Buckets {
		out.Buckets = append(out.Buckets, generated.ChangeCountBucket{
			Start:             b.Start.UTC().Format(time.RFC3339Nano),
			End:               b.End.UTC().Format(time.RFC3339Nano),
			EntitiesCreated:   b.EntitiesCreated,
			EntitiesDeleted:   b.EntitiesDeleted,
			EntitiesChanged:   b.EntitiesChanged,
			EntitiesRecreated: b.EntitiesRecreated,
			RelationsAdded:    b.RelationsAdded,
			RelationsRemoved:  b.RelationsRemoved,
			RelationsChanged:  b.RelationsChanged,
		})
	}
	for _, d := range res.DeleteSources {
		out.DeleteSources = append(out.DeleteSources, generated.DeleteSourceCount{Source: d.Source, Count: d.Count})
	}
	for _, s := range res.Scopes {
		out.Scopes = append(out.Scopes, generated.ScopeChangeCounts{Scope: s.Scope, Totals: changeCountTotals(s.CountTotals)})
	}
	return out, nil
}

func changeCountTotals(t netdiff.CountTotals) *generated.ChangeCountTotals {
	return &generated.ChangeCountTotals{
		EntitiesCreated:   t.EntitiesCreated,
		EntitiesDeleted:   t.EntitiesDeleted,
		EntitiesChanged:   t.EntitiesChanged,
		EntitiesRecreated: t.EntitiesRecreated,
		RelationsAdded:    t.RelationsAdded,
		RelationsRemoved:  t.RelationsRemoved,
		RelationsChanged:  t.RelationsChanged,
	}
}
