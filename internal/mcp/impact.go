package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/traverse"
)

// --- impact_of ---

// ImpactOfInput names the failed (or hypothetically failing) entity.
type ImpactOfInput struct {
	EntityID string `json:"entity_id" jsonschema:"the entity whose failure to propagate, by identity_fingerprint (preferred, stable across replicas), by identity written inline as type:key=value, or by id"`
	MaxDepth int    `json:"max_depth,omitempty" jsonschema:"how many propagation hops to follow, 1 to 10 (default 10)"`
	Limit    int    `json:"limit,omitempty" jsonschema:"maximum impacted entities to return (default 50, max 200); totals always cover everything"`
	AsOf     string `json:"as_of,omitempty" jsonschema:"RFC 3339 instant: propagate through the graph as it was then (event-time), instead of now — COSTLY: this is a full REPLAY of the event log from the origin into a fresh graph, not a filter. Its cost tracks the size of this tenant's log, NOT how far back you asked: two minutes costs the same as twenty-four hours. The past graphs held at once are bounded, across every tenant and surface, to four or half the CPUs if that is more; the others wait. A request that gets no turn, or cannot finish in time, returns an error naming the instant: ask for fewer instants, or retry. Never one per displayed row. A live read is in memory and entity_history is a linear range read: neither is in this class"`
}

// ImpactedEntity is one entity the failure reaches, with how it was reached.
type ImpactedEntity struct {
	Entity
	Depth int    `json:"depth" jsonschema:"propagation hops from the failed entity"`
	Via   string `json:"via" jsonschema:"relation type of the edge that propagated the impact to this entity, or \"resolved_endpoint\" when it was reached by the read-time endpoint-to-listener resolution rather than a stored relation"`
}

// ImpactOfOutput is the blast radius, nearest first.
type ImpactOfOutput struct {
	Graph     GraphMeta        `json:"graph" jsonschema:"what the answering graph holds and how fresh it is; read this before treating absence as fact"`
	Root      Entity           `json:"root" jsonschema:"the failed entity the propagation started from"`
	Impacted  []ImpactedEntity `json:"impacted"`
	Total     int              `json:"total" jsonschema:"impacted entities before the limit was applied"`
	Truncated bool             `json:"truncated"`
	ByType    []TypeCount      `json:"by_type,omitempty" jsonschema:"impacted entities per type, before the limit"`
	Aliases   int              `json:"aliases,omitempty" jsonschema:"count of high-confidence same_as aliases of the root folded into the origin (ADR 0020); the blast radius is computed for the whole canonical group"`
	Summary   string           `json:"summary" jsonschema:"a one-line natural-language summary of the blast radius"`
}

func (s *Server) impactOf(ctx context.Context, _ *mcpsdk.CallToolRequest, in ImpactOfInput) (*mcpsdk.CallToolResult, ImpactOfOutput, error) {
	if in.EntityID == "" {
		return nil, ImpactOfOutput{}, fmt.Errorf("an entity_id is required")
	}
	depth := in.MaxDepth
	if depth <= 0 || depth > maxPathDepth {
		depth = maxPathDepth
	}
	limit := clampLimit(in.Limit)
	g, err := s.graphAt(ctx, in.AsOf)
	if err != nil {
		return nil, ImpactOfOutput{}, err
	}
	rootID, ok := g.ResolveHandle(in.EntityID)
	if !ok {
		return nil, ImpactOfOutput{}, fmt.Errorf("no live entity for handle %q; use find_entities to discover entities", in.EntityID)
	}
	root, ok, deleted := g.GetEntity(rootID)
	if !ok || deleted {
		return nil, ImpactOfOutput{}, fmt.Errorf("no live entity for handle %q; use find_entities to discover entities", in.EntityID)
	}

	out := ImpactOfOutput{Root: entityOut(root, false)}
	// Alias-aware (ADR 0020 Lot B): the root's canonical group is one logical node,
	// so seed the traversal with every high-confidence same_as alias. Querying any
	// facet of a machine then yields the same blast radius, and the aliases
	// themselves are origins, not downstream impact.
	group := s.canonicalMemberIDs(g, rootID)
	out.Aliases = len(group) - 1
	found, counts := traverse.Impact(g, group, depth)
	impacted := make([]ImpactedEntity, 0, len(found))
	for _, f := range found {
		impacted = append(impacted, ImpactedEntity{Entity: entityOut(f.Entity, false), Depth: f.Depth, Via: f.Via})
	}

	sortImpacted(impacted)
	out.Total = len(impacted)
	out.ByType = sortedCounts(counts)
	if len(impacted) > limit {
		impacted = impacted[:limit]
		out.Truncated = true
	}
	out.Impacted = impacted
	out.Summary = impactSummary(root, out)
	out.Graph = s.graphMeta(g, in.AsOf)
	return nil, out, nil
}

func impactSummary(root model.Entity, out ImpactOfOutput) string {
	if out.Total == 0 {
		return fmt.Sprintf("Nothing depends on %s: its failure propagates to no other entity within the explored depth.", label(root))
	}
	parts := make([]string, 0, len(out.ByType))
	for _, tc := range out.ByType {
		parts = append(parts, fmt.Sprintf("%d %s", tc.Count, tc.Type))
	}
	return fmt.Sprintf("A failure of %s impacts %d entities: %s.", label(root), out.Total, strings.Join(parts, ", "))
}

// sortImpacted keeps the output deterministic: nearest first, then label.
func sortImpacted(impacted []ImpactedEntity) {
	sort.SliceStable(impacted, func(i, j int) bool {
		if impacted[i].Depth != impacted[j].Depth {
			return impacted[i].Depth < impacted[j].Depth
		}
		return impacted[i].Label < impacted[j].Label
	})
}
