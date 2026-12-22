package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/pathfind"
	"github.com/toise-dev/toise/internal/traverse"
)

// maxPathDepth caps find_path traversal: longer paths exist but stop being
// explainable, and BFS cost grows with the frontier. Unreachable within the cap
// is a first-class answer, not an error.
const maxPathDepth = pathfind.MaxDepth

type edge = traverse.Edge

func edgesOf(g Graph, id model.EntityID, relType string) []edge {
	return traverse.EdgesOf(g, id, relType)
}

// --- find_path ---

// FindPathInput names the two endpoints.
type FindPathInput struct {
	FromID       string `json:"from_id" jsonschema:"the start entity, by identity_fingerprint (preferred), by identity written inline as type:key=value, or by id"`
	ToID         string `json:"to_id" jsonschema:"the destination entity, by identity_fingerprint (preferred), by identity written inline as type:key=value, or by id"`
	RelationType string `json:"relation_type,omitempty" jsonschema:"only traverse relations of this type (omit to traverse any)"`
	MaxDepth     int    `json:"max_depth,omitempty" jsonschema:"maximum hops to explore, 1 to 10 (default 10)"`
	AsOf         string `json:"as_of,omitempty" jsonschema:"RFC 3339 instant: search the graph as it was then (event-time), instead of now — COSTLY: this is a full REPLAY of the event log from the origin into a fresh graph, not a filter. Its cost tracks the size of this tenant's log, NOT how far back you asked: two minutes costs the same as twenty-four hours. The past graphs held at once are bounded, across every tenant and surface, to four or half the CPUs if that is more; the others wait. A request that gets no turn, or cannot finish in time, returns an error naming the instant: ask for fewer instants, or retry. Never one per displayed row. A live read is in memory and entity_history is a linear range read: neither is in this class"`
}

// PathHop is one entity along the path with the edge that reached it.
type PathHop struct {
	Entity      Entity `json:"entity"`
	ViaRelation string `json:"via_relation,omitempty" jsonschema:"relation type of the edge that reached this hop (empty on the start entity)"`
	Direction   string `json:"direction,omitempty" jsonschema:"outgoing if the edge points from the previous hop to this one, incoming otherwise"`
}

// FindPathOutput carries the shortest path, or a first-class 'not reachable'.
type FindPathOutput struct {
	Graph     GraphMeta `json:"graph" jsonschema:"what the answering graph holds and how fresh it is; read this before treating absence as fact"`
	Reachable bool      `json:"reachable" jsonschema:"false is a real answer: no path within max_depth (NOT an error)"`
	Hops      int       `json:"hops" jsonschema:"number of edges on the path (0 when from and to are the same entity)"`
	MaxDepth  int       `json:"max_depth" jsonschema:"the hop cap that was applied; raise it if reachable=false looks wrong"`
	Path      []PathHop `json:"path,omitempty" jsonschema:"the entities along the shortest path, start first"`

	Convergences     []Entity `json:"convergences,omitempty" jsonschema:"terminal entities (an observed network.endpoint) or shared next-hop addresses (a network.address) that BOTH ends reach and deliberately do not cross: dialing the same destination is not evidence that the two ends communicate. Read convergence_note before concluding anything from them"`
	ConvergenceTotal int      `json:"convergence_total,omitempty" jsonschema:"how many shared terminal entities or next-hop addresses were found, when convergences lists fewer"`
	ConvergenceNote  string   `json:"convergence_note,omitempty" jsonschema:"what the convergences mean and what they do not mean, in words"`
}

func (s *Server) findPath(ctx context.Context, _ *mcpsdk.CallToolRequest, in FindPathInput) (*mcpsdk.CallToolResult, FindPathOutput, error) {
	if in.FromID == "" || in.ToID == "" {
		return nil, FindPathOutput{}, fmt.Errorf("both from_id and to_id are required")
	}
	depth := in.MaxDepth
	if depth <= 0 || depth > maxPathDepth {
		depth = maxPathDepth
	}
	g, err := s.graphAt(ctx, in.AsOf)
	if err != nil {
		return nil, FindPathOutput{}, err
	}
	from, fromOK := g.ResolveHandle(in.FromID)
	to, toOK := g.ResolveHandle(in.ToID)
	for _, h := range []struct {
		id     model.EntityID
		handle string
		ok     bool
	}{{from, in.FromID, fromOK}, {to, in.ToID, toOK}} {
		if !h.ok {
			return nil, FindPathOutput{}, fmt.Errorf("no live entity for handle %q; use find_entities to discover entities", h.handle)
		}
		if _, ok, deleted := g.GetEntity(h.id); !ok || deleted {
			return nil, FindPathOutput{}, fmt.Errorf("no live entity for handle %q; use find_entities to discover entities", h.handle)
		}
	}

	out := FindPathOutput{MaxDepth: depth}
	res := pathfind.Find(g, from, to, in.RelationType, depth, s.idThr)
	if res.HasConvergence {
		out.Convergences = make([]Entity, 0, len(res.Convergences))
		for _, e := range res.Convergences {
			out.Convergences = append(out.Convergences, entityOut(e, false))
		}
		out.ConvergenceTotal = res.ConvergenceTotal
		out.ConvergenceNote = pathfind.ConvergenceNote(res.ConvergenceTotal, res.AnyAddress, pathfind.MCPHopCap, pathfind.MCPFollowUp)
	}
	if !res.Reachable {
		out.Graph = s.graphMeta(g, in.AsOf)
		return nil, out, nil // reachable: false is the answer, not an error
	}
	hops := make([]PathHop, 0, len(res.Hops))
	for i := range res.Hops {
		h := &res.Hops[i]
		hops = append(hops, PathHop{
			Entity:      entityOut(h.Entity, false),
			ViaRelation: h.ViaRelation,
			Direction:   h.Direction,
		})
	}
	out.Reachable = true
	out.Path = hops
	out.Hops = len(hops) - 1
	out.Graph = s.graphMeta(g, in.AsOf)
	return nil, out, nil
}

func plural(one, many string, n int) string {
	if n == 1 {
		return one
	}
	return many
}
