package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/search"
)

// searchEntitiesDescription is the tool description shown to LLM clients for
// search_entities.
const searchEntitiesDescription = "Case-insensitive text search (exact, prefix or substring match; no typo tolerance) over the live entity graph, for human text: a hostname fragment, an IP, a service name, a pasted identity fingerprint. Use find_entities instead when you have an exact key=value attribute filter or want to enumerate a type. Live graph only — there is no as_of. Bounded: text is 2 to 128 characters, limit defaults to 20 and is capped at 50. Results are ranked exact match before prefix before substring, and matched_on says which field matched (display_name, an identity key, or identity_fingerprint). Descriptive attributes are not searched."

// SearchEntitiesInput is the input of the search_entities tool.
type SearchEntitiesInput struct {
	Text  string   `json:"text" jsonschema:"free text to find: matched case-insensitively (Unicode safe) against the display names, identity values and identity fingerprint prefixes of live entities; 2 to 128 characters after trimming. Descriptive attributes are not searched"`
	Types []string `json:"types,omitempty" jsonschema:"restrict the search to these entity types, given as exact public type names (see describe_schema); omit to search every type"`
	Limit int      `json:"limit,omitempty" jsonschema:"maximum hits to return (default 20, max 50). total still counts every match and this search has no paging: narrow the text or pass types to see more"`
}

// SearchHit is one entity matched by a text search.
type SearchHit struct {
	Entity    Entity `json:"entity" jsonschema:"the matched entity"`
	MatchedOn string `json:"matched_on" jsonschema:"which field matched: display_name, an identity key's public name, or identity_fingerprint"`
	Rank      int    `json:"rank" jsonschema:"0 exact match, 1 prefix, 2 substring"`
}

// SearchEntitiesOutput carries the search answer.
type SearchEntitiesOutput struct {
	Graph GraphMeta   `json:"graph" jsonschema:"what the answering graph holds and how fresh it is; read this before treating absence as fact"`
	Hits  []SearchHit `json:"hits" jsonschema:"matching entities, best rank first; never null — an empty array means nothing matched (see no_match)"`
	Total int         `json:"total" jsonschema:"number of entities matching the text before the limit was applied"`
	// Truncated is the flag form; Truncation below is the sentence a reader
	// actually reads. A bare boolean beside a number does not survive contact
	// with a consumer who is not already looking for the flag.
	Truncated bool `json:"truncated" jsonschema:"true if more entities matched than were returned"`
	// Truncation is set when the answer is incomplete, and says what to do
	// about it: this search deliberately has no cursor, so the only remedies
	// are narrowing the text or restricting the types.
	Truncation string `json:"truncation,omitempty" jsonschema:"set when the answer is incomplete: how many of how many, and that this search has no paging — narrow the text or pass types. Absent means this answer is complete"`
	// NoMatch is set only on an empty result and names what was actually
	// searched, so a clean zero is not mistaken for a fact about the fleet.
	// Descriptive attributes and past instants are deliberately outside the
	// search, and the sentence says where each of those questions goes instead.
	NoMatch string `json:"no_match,omitempty" jsonschema:"set only when nothing matched: what was searched (display names, identity values and identity fingerprint prefixes of live entities — not descriptive attributes, not past instants), and where to go instead — find_entities for exact attribute filters, describe_schema for type names"`
}

func (s *Server) searchEntities(ctx context.Context, _ *mcpsdk.CallToolRequest, in SearchEntitiesInput) (*mcpsdk.CallToolResult, SearchEntitiesOutput, error) {
	hits, total, err := search.Search(s.graph, in.Text, in.Types, in.Limit)
	if err != nil {
		return nil, SearchEntitiesOutput{}, err
	}

	out := SearchEntitiesOutput{
		Graph:     s.graphMeta(s.graph, ""),
		Total:     total,
		Truncated: total > len(hits),
	}
	if out.Truncated {
		out.Truncation = fmt.Sprintf(
			"%d of %d returned; this search has no paging: narrow the text or pass types",
			len(hits), total)
	}
	if total == 0 {
		out.NoMatch = "nothing matched: the text was compared case-insensitively against the display names, identity values and identity fingerprint prefixes of this tenant's live entities — descriptive attributes are not searched, and past instants are not searchable here. Try a shorter fragment or another spelling; use find_entities for exact attribute filters and describe_schema for the exact type names"
	}

	out.Hits = make([]SearchHit, len(hits))
	for i, h := range hits {
		ent := entityOutV(h.Entity, false, false)
		s.attachProducers(s.graph, &ent, h.Entity.ID, false, "")
		out.Hits[i] = SearchHit{Entity: ent, MatchedOn: h.MatchedOn, Rank: h.Rank}
	}
	return nil, out, nil
}
