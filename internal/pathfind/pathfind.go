// Package pathfind holds the shortest-path and convergence logic that the MCP
// find_path tool answers from.
package pathfind

import (
	"fmt"
	"sort"

	"github.com/toise-dev/toise/internal/canonical"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/traverse"
)

// MaxDepth caps path traversal: longer paths exist but stop being explainable,
// and BFS cost grows with the frontier. Unreachable within the cap is a
// first-class answer, not an error.
const MaxDepth = 10

// MaxConvergences caps how many shared terminals are listed; the total is
// reported separately so a long list is never silently cut.
const MaxConvergences = 10

// MCPHopCap is the hop-cap vocabulary of the MCP surface, whose find_path
// tool takes a max_depth argument. Passing it to ConvergenceNote keeps the
// MCP note byte-identical to what shipped before the vocabulary became a
// parameter.
const MCPHopCap = "max_depth"

// MCPFollowUp is the MCP surface's closing sentence: get_neighbors is the
// tool an MCP caller has for looking at who else reaches a terminal.
const MCPFollowUp = "Call get_neighbors on one to see who else dials it."

// Hop is one entity along a path with the edge that reached it. ViaRelation
// and Direction are empty on the start hop.
type Hop struct {
	Entity      model.Entity
	ViaRelation string
	Direction   string
}

// Result is the outcome of Find: either a reachable path, or a first-class
// "not reachable" possibly accompanied by shared convergences.
type Result struct {
	Reachable bool
	// Hops holds the path start-first, one entry per entity (edges + 1); nil
	// when unreachable.
	Hops []Hop
	// Convergences are the shared live terminal entities, sorted by
	// IdentityHash ascending and capped at MaxConvergences.
	Convergences []model.Entity
	// ConvergenceTotal is how many shared terminal entities exist, even when
	// Convergences lists fewer.
	ConvergenceTotal int
	// AnyAddress reports whether any shared terminal — listed or cut by the
	// cap — is a network address.
	AnyAddress bool
	// HasConvergence is true iff the two walks shared at least one terminal,
	// even when all of them were deleted and so none could be listed.
	HasConvergence bool
}

// Find walks the graph breadth-first from `from` toward `to` up to `depth`
// hops, and, when no path exists, walks backward from `to` to report shared
// terminal entities as convergences. depth is used as given; the caller clamps.
// idThreshold is the minimum same_as confidence that may connect a path.
func Find(g traverse.Graph, from, to model.EntityID, relType string, depth int, idThreshold float64) Result {
	w := walkPaths(g, from, to, relType, depth, idThreshold)
	if !w.found && len(w.terminals) > 0 {
		// The two ends may still share a destination. Say which one, rather than
		// leaving the caller with a bare denial: the shared endpoint IS the finding,
		// and it is what a false path was built out of before (#442).
		back := walkPaths(g, to, from, relType, depth, idThreshold)
		shared := make([]model.EntityID, 0, len(w.terminals))
		for id := range w.terminals {
			if _, ok := back.terminals[id]; ok {
				shared = append(shared, id)
			}
		}
		if len(shared) > 0 {
			res := Result{HasConvergence: true}
			res.Convergences, res.ConvergenceTotal, res.AnyAddress = convergenceEntities(g, shared)
			return res
		}
	}
	if !w.found {
		return Result{}
	}
	var hops []Hop
	for cur := to; ; {
		p := w.parents[cur]
		ent, _, _ := g.GetEntity(cur)
		hop := Hop{Entity: ent}
		if cur != from {
			hop.ViaRelation = p.via.Rel.Type
			hop.Direction = p.via.Direction
		}
		hops = append(hops, hop)
		if cur == from {
			break
		}
		cur = p.prev
	}
	for i, j := 0, len(hops)-1; i < j; i, j = i+1, j-1 {
		hops[i], hops[j] = hops[j], hops[i]
	}
	return Result{Reachable: true, Hops: hops}
}

// cameFrom records the edge a BFS arrived by, for path reconstruction.
type cameFrom struct {
	prev model.EntityID
	via  traverse.Edge
}

// pathWalk is the result of one bounded BFS.
type pathWalk struct {
	parents   map[model.EntityID]cameFrom
	terminals map[model.EntityID]struct{}
	found     bool
}

// walkPaths explores g from start, breadth-first, up to depth hops, stopping
// early if goal is reached.
//
// A terminal entity (ADR 0032: an observed endpoint is a destination, not a
// waypoint) may be reached, and may be the start, but may only be LEFT by an
// edge it is itself the source of. Walking back down a dependency that arrived
// at it is refused: that shape can only ever mean two dependents dial the same
// destination, and rendering it as a hop reports a convergence as a route
// (#442). The test is the edge direction, not the type, so the address join
// ADR 0032 section 3 still owes us (#443) will traverse the day it exists.
// Every refusal is recorded, so the caller can be given the convergence
// instead of a bare "not reachable".
func walkPaths(g traverse.Graph, start, goal model.EntityID, relType string, depth int, idThreshold float64) pathWalk {
	w := pathWalk{
		parents:   map[model.EntityID]cameFrom{start: {}},
		terminals: map[model.EntityID]struct{}{},
		found:     start == goal,
	}
	frontier := []model.EntityID{start}
	for d := 0; d < depth && len(frontier) > 0 && !w.found; d++ {
		var next []model.EntityID
		for _, cur := range frontier {
			terminal := false
			// arrivedBy is the relation type this BFS reached cur through, empty at
			// the start. Some types may be crossed only by CHANGING relation type,
			// which is what separates a real crossing from a convergence wearing the
			// same shape — see model.CrossingNeedsADifferentRelation.
			arrivedBy := ""
			if cur != start {
				if ent, ok, _ := g.GetEntity(cur); ok {
					if model.IsTerminalEntityType(ent.Type) {
						terminal = true
					}
					if model.CrossingNeedsADifferentRelation(ent.Type) {
						arrivedBy = w.parents[cur].via.Rel.Type
					}
				}
			}
			edges := traverse.EdgesOf(g, cur, relType)
			for i := range edges {
				e := &edges[i]
				if terminal && e.Direction != "outgoing" {
					w.terminals[cur] = struct{}{}
					continue
				}
				// Leaving by the type we arrived by is a convergence, not a path: one
				// MAC heard on two interfaces of a host does not link them, and
				// traffic does not cross from one bond member to another. Recorded as
				// a terminal so the caller is given the convergence rather than a bare
				// "not reachable", exactly as for an endpoint.
				if arrivedBy != "" && e.Rel.Type == arrivedBy {
					w.terminals[cur] = struct{}{}
					continue
				}
				// Alias-aware (ADR 0020 Lot B): a same_as belief connects a path only
				// at/above the confidence threshold — a weak alias must not create a
				// spurious route. A strong one does, and shows as a same_as hop.
				if e.Rel.Type == model.RelSameAs {
					if c, ok := canonical.Confidence(e.Rel); !ok || c < idThreshold {
						continue
					}
				}
				if _, seen := w.parents[e.Other]; seen {
					continue
				}
				w.parents[e.Other] = cameFrom{prev: cur, via: *e}
				if e.Other == goal {
					w.found = true
					break
				}
				next = append(next, e.Other)
			}
			if w.found {
				break
			}
		}
		frontier = next
	}
	return w
}

// convergenceEntities renders the shared terminals, deterministically ordered
// and capped, with the true total. Deleted or missing entities are skipped.
// anyAddress is computed over every live terminal BEFORE the cap is applied:
// an address sorting past the listed window still changes what the finding
// means, and the flag describes the finding, not the truncated view of it.
func convergenceEntities(g traverse.Graph, ids []model.EntityID) (listed []model.Entity, total int, anyAddress bool) {
	listed = make([]model.Entity, 0, len(ids))
	for _, id := range ids {
		ent, ok, deleted := g.GetEntity(id)
		if !ok || deleted {
			continue
		}
		if ent.Type == model.TypeNetworkAddress {
			anyAddress = true
		}
		listed = append(listed, ent)
	}
	sort.Slice(listed, func(i, j int) bool { return listed[i].IdentityHash() < listed[j].IdentityHash() })
	total = len(listed)
	if total > MaxConvergences {
		listed = listed[:MaxConvergences]
	}
	return listed, total, anyAddress
}

// ConvergenceNote states what a convergence means and what it does not, in a
// sentence: a flag nobody reads is a flag ignored. hopCap names the caller's
// hop limit in its own surface vocabulary (MCPHopCap on MCP, "maxHops" on
// GraphQL), and followUp is the closing sentence pointing at that surface's
// own tool for inspecting a terminal, period included.
func ConvergenceNote(n int, anyAddress bool, hopCap, followUp string) string {
	subject := "this destination"
	if n > 1 {
		subject = "these destinations"
	}
	noun := "entities"
	if n == 1 {
		noun = "entity"
	}
	note := fmt.Sprintf("no path within %s, but both ends depend on %d shared terminal %s. "+
		"They were reached from both sides and NOT crossed: dialing %s is not evidence that the two ends "+
		"communicate with each other, and treating it as a hop is how a convergence gets reported as a route. "+
		"%s",
		hopCap, n, noun, subject, followUp)
	if anyAddress {
		note += " A shared network.address means both ends reach the same address, typically the same gateway address they route via: each emits towards it, which is not evidence that they communicate with each other, and nothing here observed a path between them."
	}
	return note
}
