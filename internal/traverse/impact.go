package traverse

import (
	"github.com/toise-dev/toise/internal/model"
)

// ViaResolvedEndpoint marks impact reached through a read-time endpoint-to-
// listener resolution rather than a stored relation.
const ViaResolvedEndpoint = "resolved_endpoint"

// Impacted is one entity a failure reaches, with how it was reached.
type Impacted struct {
	Entity model.Entity
	Depth  int
	Via    string
}

// endpointIndex lazily builds a reverse map from resolved target to the
// network endpoints that resolve onto it. The graph stores no edge between
// them, so impact traversal needs this to bridge endpoints to their
// canonical listeners or hosts.
type endpointIndex struct {
	built  bool
	byDest map[model.EntityID][]model.Entity
}

// endpointsFor returns the network endpoints that resolve onto target,
// building the index on first use. Only listeners and hosts can be
// resolution targets, so other types return nil without building anything.
func (ix *endpointIndex) endpointsFor(g Graph, target model.Entity) []model.Entity {
	switch target.Type {
	case model.TypeServiceListener, model.TypeHost:
	default:
		return nil
	}
	if !ix.built {
		ix.built = true
		ix.byDest = make(map[model.EntityID][]model.Entity)
		for _, ep := range g.ListEntities(model.TypeNetworkEndpoint) {
			res, ok := ResolveEndpoint(g, ep)
			if !ok {
				continue
			}
			ix.byDest[res.ID] = append(ix.byDest[res.ID], ep)
		}
	}
	return ix.byDest[target.ID]
}

// ImpactPropagates says whether a failure at the entity `failed` crosses edge e
// to reach e.Other, per the relation type's registered flow direction:
// dependency edges (runs_on) carry impact from To to From, containment edges
// (has_interface) from From to To, connectivity both ways (#136).
func ImpactPropagates(e *Edge, failed model.EntityID) bool {
	switch model.ImpactFlowOf(e.Rel.Type) {
	case model.ImpactToFrom:
		return e.Rel.To == failed
	case model.ImpactFromTo:
		return e.Rel.From == failed
	case model.ImpactNone:
		return false // identity belief (same_as), not a failure path
	default: // ImpactBoth
		return true
	}
}

// Impact propagates a failure of the seed entities (one logical node, already
// folded by the caller) up to depth hops. Stored edges carry it per their
// registered direction; endpoints that resolve onto a reached listener or
// host are bridged at read time. Entities come back in discovery order; the
// seeds themselves are origins and never listed.
func Impact(g Graph, seeds []model.EntityID, depth int) (impacted []Impacted, byType map[string]int) {
	visited := make(map[model.EntityID]struct{}, len(seeds))
	for _, id := range seeds {
		visited[id] = struct{}{}
	}
	frontier := append([]model.EntityID(nil), seeds...)
	byType = map[string]int{}
	var epIndex endpointIndex
	for d := 1; d <= depth && len(frontier) > 0; d++ {
		var next []model.EntityID
		for _, cur := range frontier {
			edges := EdgesOf(g, cur, "")
			for i := range edges {
				e := &edges[i]
				if !ImpactPropagates(e, cur) {
					continue
				}
				if _, seen := visited[e.Other]; seen {
					continue
				}
				visited[e.Other] = struct{}{}
				next = append(next, e.Other)
				ent, _, _ := g.GetEntity(e.Other)
				impacted = append(impacted, Impacted{Entity: ent, Depth: d, Via: e.Rel.Type})
				byType[ent.Type]++
			}
			// Endpoints that resolve onto cur are not stored as related to it, so
			// bridge them here; their stored depends_on edges then reach the
			// dependents on the next level.
			curEnt, _, _ := g.GetEntity(cur)
			for _, ep := range epIndex.endpointsFor(g, curEnt) {
				if _, seen := visited[ep.ID]; seen {
					continue
				}
				visited[ep.ID] = struct{}{}
				next = append(next, ep.ID)
				impacted = append(impacted, Impacted{Entity: ep, Depth: d, Via: ViaResolvedEndpoint})
				byType[ep.Type]++
			}
		}
		frontier = next
	}
	return impacted, byType
}
