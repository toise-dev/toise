package resolvers

import (
	"context"
	"fmt"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/pathfind"
)

// Path finds the shortest route between two entities, mirroring the MCP
// find_path tool. Unreachable within maxHops is an answer (reachable=false
// plus convergences), not an error; unknown or deleted endpoints yield null.
func (r *queryResolver) Path(ctx context.Context, from, to string, maxHops *int, relationType, asOf *string) (*generated.Path, error) {
	depth := pathfind.MaxDepth
	if maxHops != nil {
		if *maxHops < 1 || *maxHops > 10 {
			return nil, fmt.Errorf("maxHops must be between 1 and 10")
		}
		depth = *maxHops
	}

	g, err := r.graphAt(ctx, asOf)
	if err != nil {
		return nil, err
	}

	fromID, ok := g.ResolveHandle(from)
	if !ok {
		return nil, nil
	}
	fromEntity, ok, deleted := g.GetEntity(fromID)
	if !ok || deleted {
		return nil, nil
	}

	toID, ok := g.ResolveHandle(to)
	if !ok {
		return nil, nil
	}
	toEntity, ok, deleted := g.GetEntity(toID)
	if !ok || deleted {
		return nil, nil
	}

	relType := ""
	if relationType != nil {
		relType = *relationType
	}

	res := pathfind.Find(g, fromID, toID, relType, depth, r.identityThreshold())

	out := &generated.Path{
		From:         entityToGQL(fromEntity, false),
		To:           entityToGQL(toEntity, false),
		Reachable:    res.Reachable,
		MaxHops:      depth,
		Path:         make([]generated.PathHop, 0, len(res.Hops)),
		Convergences: make([]generated.Entity, 0, len(res.Convergences)),
	}

	if res.Reachable {
		// Hops counts edges: one less than the entities on the path.
		out.Hops = len(res.Hops) - 1
		for i := range res.Hops {
			h := &res.Hops[i]
			hop := generated.PathHop{Entity: entityToGQL(h.Entity, false)}
			if h.ViaRelation != "" {
				via := h.ViaRelation
				hop.ViaRelation = &via
			}
			if h.Direction != "" {
				dir := h.Direction
				hop.Direction = &dir
			}
			out.Path = append(out.Path, hop)
		}
		return out, nil
	}

	// Unreachable: report the terminal entities both ends reach, if any.
	for _, c := range res.Convergences {
		out.Convergences = append(out.Convergences, *entityToGQL(c, false))
	}
	out.ConvergenceTotal = res.ConvergenceTotal
	if res.HasConvergence {
		note := pathfind.ConvergenceNote(res.ConvergenceTotal, res.AnyAddress, "maxHops", "Query the relations targeting one of them to see who else dials it.")
		out.ConvergenceNote = &note
	}
	return out, nil
}
