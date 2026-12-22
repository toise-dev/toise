package resolvers

import (
	"context"
	"fmt"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/search"
)

// SearchEntities is the fuzzy text search over the live graph: one linear
// pass over the tenant's live entities, ranked exact before prefix before
// substring. There is deliberately no asOf variant — a past-instant search
// would replay the whole event log per keystroke.
func (r *queryResolver) SearchEntities(ctx context.Context, text string, types []string, first *int) (*generated.EntitySearch, error) {
	limit := search.DefaultLimit
	if first != nil {
		if *first < 1 || *first > search.MaxLimit {
			return nil, fmt.Errorf("first must be between 1 and 50")
		}
		limit = *first
	}

	hits, total, err := search.Search(r.Graph, text, types, limit)
	if err != nil {
		return nil, fmt.Errorf("search entities: %w", err)
	}

	gqlHits := make([]generated.EntitySearchHit, 0, len(hits))
	for _, h := range hits {
		gqlHits = append(gqlHits, generated.EntitySearchHit{
			Entity:    entityToGQL(h.Entity, false),
			MatchedOn: h.MatchedOn,
			Rank:      h.Rank,
		})
	}

	return &generated.EntitySearch{
		Hits:      gqlHits,
		Total:     total,
		Truncated: total > len(hits),
	}, nil
}
