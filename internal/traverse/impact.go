package traverse

import (
	"sort"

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

// endpointIndex bridges resolved targets to the network endpoints that resolve
// onto them. The graph stores no edge between them, so impact traversal needs
// this to reach the endpoints' stored depends_on edges. For a Graph that
// offers ResolveIndex, candidates are gathered per target and verified, so the
// cost is proportional to the answer; otherwise a full reverse map is built
// once over every endpoint.
type endpointIndex struct {
	built  bool
	byDest map[model.EntityID][]model.Entity
	// resolved memoizes the per-target candidate verification.
	resolved map[model.EntityID][]model.Entity
}

// endpointsFor returns the network endpoints that resolve onto target,
// sorted by EntityID ascending. Only listeners and hosts can be resolution
// targets, so other types return nil without any work.
func (ix *endpointIndex) endpointsFor(g Graph, target model.Entity) []model.Entity {
	switch target.Type {
	case model.TypeServiceListener, model.TypeHost:
	default:
		return nil
	}
	if ri, ok := g.(ResolveIndex); ok {
		return ix.endpointsForIndexed(ri, g, target)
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

// endpointsForIndexed gathers only the endpoints that could possibly resolve
// onto target and verifies each with ResolveEndpoint. Every resolution path
// onto a listener or host goes through the listener's bind address, one of
// the host's interface addresses, or the host's host.id, so this candidate
// set is complete without scanning the fleet.
func (ix *endpointIndex) endpointsForIndexed(ri ResolveIndex, g Graph, target model.Entity) []model.Entity {
	if eps, memo := ix.resolved[target.ID]; memo {
		return eps
	}
	seen := make(map[model.EntityID]struct{})
	var out []model.Entity
	add := func(cands []model.Entity) {
		for _, ep := range cands {
			if _, dup := seen[ep.ID]; dup {
				continue
			}
			seen[ep.ID] = struct{}{}
			if res, ok := ResolveEndpoint(g, ep); ok && res.ID == target.ID {
				out = append(out, ep)
			}
		}
	}
	switch target.Type {
	case model.TypeServiceListener:
		if addr := attrValue(target, "listen.address"); addr != "" {
			add(ri.EndpointsByAddress(addr))
		}
		if h, ok := listenerHost(g, target); ok {
			add(hostEndpointCandidates(ri, g, h))
		}
	case model.TypeHost:
		add(hostEndpointCandidates(ri, g, target))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if ix.resolved == nil {
		ix.resolved = make(map[model.EntityID][]model.Entity)
	}
	ix.resolved[target.ID] = out
	return out
}

// listenerHost returns the live host a listener runs on.
func listenerHost(g Graph, l model.Entity) (model.Entity, bool) {
	for _, r := range g.RelationsTouching(l.ID, model.RelRunsOn) {
		if r.From != l.ID {
			continue
		}
		if h, ok, deleted := g.GetEntity(r.To); ok && !deleted && h.Type == model.TypeHost {
			return h, true
		}
	}
	return model.Entity{}, false
}

// hostEndpointCandidates lists the endpoints addressing one of the host's
// interface addresses (host has_interface iface <- bound_to address) or
// scoped to the host's host.id. Candidates may not resolve onto the host;
// the caller verifies each one.
func hostEndpointCandidates(ri ResolveIndex, g Graph, h model.Entity) []model.Entity {
	var cands []model.Entity
	for _, hi := range g.RelationsTouching(h.ID, model.RelHasInterface) {
		if hi.From != h.ID {
			continue
		}
		for _, bt := range g.RelationsTouching(hi.To, model.RelBoundTo) {
			if bt.To != hi.To {
				continue
			}
			a, ok, deleted := g.GetEntity(bt.From)
			if !ok || deleted || a.Type != model.TypeNetworkAddress {
				continue
			}
			if v := identityValue(a, "network.address"); v != "" {
				cands = append(cands, ri.EndpointsByAddress(v)...)
			}
		}
	}
	if hostID := identityValue(h, "host.id"); hostID != "" {
		cands = append(cands, ri.EndpointsByHostID(hostID)...)
	}
	return cands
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
