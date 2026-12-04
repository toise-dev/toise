package resolvers

import (
	"context"
	"fmt"
	"sort"

	"github.com/toise-dev/toise/internal/canonical"
	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/traverse"
)

func (r *queryResolver) Impact(ctx context.Context, id string, maxDepth, limit *int, asOf *string) (*generated.Impact, error) {
	depth := 10
	if maxDepth != nil {
		if *maxDepth < 1 || *maxDepth > 10 {
			return nil, fmt.Errorf("maxDepth must be between 1 and 10")
		}
		depth = *maxDepth
	}

	lim := 50
	if limit != nil {
		if *limit < 1 || *limit > MaxPageSize {
			return nil, fmt.Errorf("limit must be between 1 and %d", MaxPageSize)
		}
		lim = *limit
	}

	g, err := r.graphAt(ctx, asOf)
	if err != nil {
		return nil, err
	}

	rootID, ok := g.ResolveHandle(id)
	if !ok {
		return nil, nil
	}
	root, ok, deleted := g.GetEntity(rootID)
	if !ok || deleted {
		return nil, nil
	}

	members, _ := canonical.Walk(g, rootID, r.identityThreshold())
	found, counts := traverse.Impact(g, members, depth)

	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if a.Depth != b.Depth {
			return a.Depth < b.Depth
		}
		an, bn := model.DisplayName(a.Entity), model.DisplayName(b.Entity)
		if an != bn {
			return an < bn
		}
		return a.Entity.ID < b.Entity.ID
	})

	total := len(found)
	truncated := total > lim
	if len(found) > lim {
		found = found[:lim]
	}

	impacted := make([]generated.ImpactedEntity, 0, len(found))
	for _, f := range found {
		impacted = append(impacted, generated.ImpactedEntity{
			Entity: entityToGQL(f.Entity, false),
			Depth:  f.Depth,
			Via:    f.Via,
		})
	}

	byType := make([]generated.ImpactTypeCount, 0, len(counts))
	for typ, count := range counts {
		byType = append(byType, generated.ImpactTypeCount{Type: typ, Count: count})
	}
	sort.Slice(byType, func(i, j int) bool {
		if byType[i].Count != byType[j].Count {
			return byType[i].Count > byType[j].Count
		}
		return byType[i].Type < byType[j].Type
	})

	return &generated.Impact{
		Root:      entityToGQL(root, false),
		Impacted:  impacted,
		Total:     total,
		Truncated: truncated,
		ByType:    byType,
		Aliases:   len(members) - 1,
	}, nil
}
