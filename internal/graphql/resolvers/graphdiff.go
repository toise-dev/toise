package resolvers

import (
	"context"
	"fmt"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/netdiff"
)

func (r *queryResolver) GraphDiff(ctx context.Context, from string, to, entityType, relationType *string, limit *int, around *string, depth *int) (*generated.GraphDiff, error) {
	aroundStr := graphDiffString(around)
	depthVal := 0
	if depth != nil {
		depthVal = *depth
		if depthVal == 0 {
			// an explicit 0 is out of range, not "not given"
			depthVal = -1
		}
	}
	// Validate the neighborhood inputs before anything else so bad input fails fast.
	depthEff, err := netdiff.AroundDepth(aroundStr, depthVal)
	if err != nil {
		return nil, err
	}
	var aroundEnt model.Entity
	var set map[model.EntityID]struct{}
	if aroundStr != "" {
		ent, resolveErr := netdiff.ResolveAround(r.Graph, aroundStr)
		if resolveErr != nil {
			return nil, resolveErr
		}
		aroundEnt = ent
		nb, nbErr := netdiff.Neighborhood(r.Graph, ent.ID, depthEff)
		if nbErr != nil {
			return nil, nbErr
		}
		set = nb
	}

	start, end, err := r.changeWindow(nil, &from, to)
	if err != nil {
		return nil, err
	}

	n := 50
	if limit != nil {
		n = *limit
	}
	if n < 1 || n > MaxPageSize {
		return nil, fmt.Errorf("limit: %d is outside 1..%d; totals always count everything, so ask for at most %d per list", n, MaxPageSize, MaxPageSize)
	}

	ents, err := netdiff.Collect(ctx, r.Store, start, end)
	if err != nil {
		return nil, err
	}
	if aroundStr != "" {
		ext, extErr := netdiff.ExtendByWindow(set, ents)
		if extErr != nil {
			return nil, extErr
		}
		set = ext
	}
	res := netdiff.Fold(ents, netdiff.Filter{
		EntityType:   graphDiffString(entityType),
		RelationType: graphDiffString(relationType),
		Entities:     set,
	}, n)
	if fillErr := netdiff.FillValues(ctx, r.Store, &res); fillErr != nil {
		return nil, fillErr
	}

	out := &generated.GraphDiff{
		From:      start.UTC().Format(time.RFC3339Nano),
		To:        end.Add(-time.Nanosecond).UTC().Format(time.RFC3339Nano),
		Summary:   netdiff.Summary(res.Totals),
		Truncated: res.Truncated,
		Totals: &generated.GraphDiffTotals{
			EntitiesCreated:    res.Totals.EntitiesCreated,
			EntitiesDeleted:    res.Totals.EntitiesDeleted,
			EntitiesChanged:    res.Totals.EntitiesChanged,
			EntitiesTransient:  res.Totals.EntitiesTransient,
			RelationsAdded:     res.Totals.RelationsAdded,
			RelationsRemoved:   res.Totals.RelationsRemoved,
			RelationsChanged:   res.Totals.RelationsChanged,
			RelationsTransient: res.Totals.RelationsTransient,
		},
		EntitiesCreated:    []generated.Entity{},
		EntitiesDeleted:    []generated.DeletedEntity{},
		EntitiesChanged:    []generated.ChangedEntity{},
		EntitiesTransient:  []generated.DeletedEntity{},
		RelationsAdded:     []generated.Relation{},
		RelationsRemoved:   []generated.Relation{},
		RelationsChanged:   []generated.Relation{},
		RelationsTransient: []generated.Relation{},
	}
	if w := netdiff.HorizonWarning(r.Store.PruneHorizon(), start, end.Add(-time.Nanosecond)); w != "" {
		out.Covered = &w
	}
	if aroundStr != "" {
		out.Around = &generated.GraphDiffAround{
			Entity:           entityToGQL(aroundEnt, false),
			Depth:            depthEff,
			NeighborhoodSize: len(set),
		}
	}

	for _, e := range res.EntitiesCreated {
		out.EntitiesCreated = append(out.EntitiesCreated, *entityToGQL(e, false))
	}
	for i := range res.EntitiesDeleted {
		d := &res.EntitiesDeleted[i]
		out.EntitiesDeleted = append(out.EntitiesDeleted, deletedEntityToGQL(d))
	}
	for i := range res.EntitiesChanged {
		c := &res.EntitiesChanged[i]
		keys := c.ChangedKeys
		if keys == nil {
			keys = []string{}
		}
		out.EntitiesChanged = append(out.EntitiesChanged, generated.ChangedEntity{
			Entity:        entityToGQL(c.Entity, false),
			ChangedKeys:   keys,
			ChangedValues: valueChangesToGQL(c.Values),
			StateChanged:  c.StateChanged,
		})
	}
	for i := range res.EntitiesTransient {
		d := &res.EntitiesTransient[i]
		out.EntitiesTransient = append(out.EntitiesTransient, deletedEntityToGQL(d))
	}
	fp := windowFingerprints(netdiff.Events(ents), graphFingerprints(r.Graph))
	for _, rel := range res.RelationsAdded {
		out.RelationsAdded = append(out.RelationsAdded, *relationToGQL(rel, fp))
	}
	for _, rel := range res.RelationsRemoved {
		out.RelationsRemoved = append(out.RelationsRemoved, *relationToGQL(rel, fp))
	}
	for _, rel := range res.RelationsChanged {
		out.RelationsChanged = append(out.RelationsChanged, *relationToGQL(rel, fp))
	}
	for _, rel := range res.RelationsTransient {
		out.RelationsTransient = append(out.RelationsTransient, *relationToGQL(rel, fp))
	}

	return out, nil
}

func deletedEntityToGQL(d *netdiff.DeletedEntity) generated.DeletedEntity {
	out := generated.DeletedEntity{Entity: entityToGQL(d.Entity, true)}
	if s := string(d.DeleteSource); s != "" {
		out.DeleteSource = &s
	}
	if r := d.DeleteReason; r != "" {
		out.DeleteReason = &r
	}
	return out
}

func graphDiffString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
