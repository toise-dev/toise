package netdiff

import (
	"fmt"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/traverse"
)

const (
	// AroundDefaultDepth is the hop count used when around is given without
	// a depth.
	AroundDefaultDepth = 2
	// AroundMaxDepth caps the requested depth: the neighborhood grows with
	// the branching factor and past a few hops it is usually the whole graph.
	AroundMaxDepth = 4
	// AroundMaxEntities caps the materialized neighborhood set so a hub
	// entity cannot exhaust memory.
	AroundMaxEntities = 100_000
)

// AroundGraph is a graph that can also resolve a caller-facing handle (name,
// address...) to an entity ID.
type AroundGraph interface {
	traverse.Graph
	ResolveHandle(handle string) (model.EntityID, bool)
}

// AroundDepth validates the around/depth pair. A nil depth means the caller
// did not give one. Without around, any depth (even 0) is a caller error since
// there is nothing to measure hops from; with around and no depth, the default
// applies.
func AroundDepth(around string, depth *int) (int, error) {
	if around == "" {
		if depth != nil {
			return 0, fmt.Errorf("depth needs around: it sets how many hops of neighborhood to keep")
		}
		return 0, nil
	}
	if depth == nil {
		return AroundDefaultDepth, nil
	}
	if *depth < 1 || *depth > AroundMaxDepth {
		return 0, fmt.Errorf("depth %d is outside 1..%d", *depth, AroundMaxDepth)
	}
	return *depth, nil
}

// ResolveAround resolves the around handle to a live entity. A handle that
// does not resolve, an entity that was never seen, and an entity that was
// deleted all fail the same way: the caller cannot center a live-graph
// neighborhood on any of them.
func ResolveAround(g AroundGraph, handle string) (model.Entity, error) {
	id, ok := g.ResolveHandle(handle)
	if !ok {
		return model.Entity{}, fmt.Errorf("around %q is not in the live graph (it may have been deleted); read it with entity_history, or call graph_diff without around", handle)
	}
	ent, found, deleted := g.GetEntity(id)
	if !found || deleted {
		return model.Entity{}, fmt.Errorf("around %q is not in the live graph (it may have been deleted); read it with entity_history, or call graph_diff without around", handle)
	}
	return ent, nil
}

// Neighborhood returns the set of entities within depth hops of start in the
// live graph, start included. Traversal is a plain BFS over live edges, so
// anything the graph no longer holds (removed links, deleted neighbors) is
// invisible here; ExtendByWindow covers that side.
func Neighborhood(g traverse.Graph, start model.EntityID, depth int) (map[model.EntityID]struct{}, error) {
	set := map[model.EntityID]struct{}{start: {}}
	frontier := []model.EntityID{start}
	for hop := 0; hop < depth && len(frontier) > 0; hop++ {
		var next []model.EntityID
		for _, cur := range frontier {
			edges := traverse.EdgesOf(g, cur, "")
			for i := range edges {
				other := edges[i].Other
				if _, seen := set[other]; seen {
					continue
				}
				set[other] = struct{}{}
				next = append(next, other)
				if len(set) > AroundMaxEntities {
					return nil, fmt.Errorf("neighborhood exceeds %d entities; use a smaller depth", AroundMaxEntities)
				}
			}
		}
		frontier = next
	}
	return set, nil
}

// ExtendByWindow returns a new set: the input set plus, for every relation
// event in entries touching the input set, the other endpoint. This catches
// links removed in the window and neighbors deleted in the window, which the
// live graph no longer holds. It is one pass and not recursive: additions are
// never used to grow the set further, so the window cannot chain the
// neighborhood outward beyond one event hop.
func ExtendByWindow(set map[model.EntityID]struct{}, entries []Entry) (map[model.EntityID]struct{}, error) {
	out := make(map[model.EntityID]struct{}, len(set))
	for id := range set {
		out[id] = struct{}{}
	}
	for i := range entries {
		re := entries[i].Event.Relation
		if re == nil {
			continue
		}
		_, fromIn := set[re.Relation.From]
		_, toIn := set[re.Relation.To]
		var other model.EntityID
		switch {
		case fromIn && !toIn:
			other = re.Relation.To
		case toIn && !fromIn:
			other = re.Relation.From
		default:
			continue
		}
		if _, seen := out[other]; seen {
			continue
		}
		out[other] = struct{}{}
		if len(out) > AroundMaxEntities {
			return nil, fmt.Errorf("neighborhood exceeds %d entities once the relations changed in the window are added; use a smaller depth or a shorter window", AroundMaxEntities)
		}
	}
	return out, nil
}
