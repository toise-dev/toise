package mcp

import (
	"context"
	"errors"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

// GroupSummaryInput is the input of the group_summary tool.
type GroupSummaryInput struct {
	Key          string   `json:"key" jsonschema:"the attribute key whose values form the groups, e.g. senhub.location.site; every spelling of a renamed key is read"`
	NoInherit    bool     `json:"no_inherit,omitempty" jsonschema:"count only the entities that carry the value themselves; by default an entity without one takes the value of what it is placed on (runs_on, scheduled_on, installed_on, bound_to, listens_on, has_interface, has_route)"`
	IncludeTypes []string `json:"include_types,omitempty" jsonschema:"count only these entity types; every type when empty. Group membership is still decided on the whole graph"`
	ExcludeTypes []string `json:"exclude_types,omitempty" jsonschema:"never count these entity types, nor a relation with an end of one of them"`
	AsOf         string   `json:"as_of,omitempty" jsonschema:"RFC 3339 instant: summarize the graph as it was then - COSTLY: a full replay of the event log, like every as_of"`
}

// GroupSummaryOutput: every group's count adds up to total_entities; every
// internal_relations and link count adds up to total_relations.
type GroupSummaryOutput struct {
	Key            string              `json:"key"`
	TotalEntities  int                 `json:"total_entities"`
	TotalRelations int                 `json:"total_relations"`
	Groups         []GroupSummaryGroup `json:"groups" jsonschema:"most populated first; the group without a value (empty string) comes last"`
	Links          []GroupSummaryLink  `json:"links" jsonschema:"relations from one group to a different one, most numerous first"`
}

type GroupSummaryGroup struct {
	Value             string           `json:"value" jsonschema:"the value; empty for entities that have none, even by inheritance"`
	Count             int              `json:"count"`
	Direct            int              `json:"direct" jsonschema:"of count, the entities that carry the value themselves rather than inherit it"`
	ByType            []GroupTypeCount `json:"by_type"`
	InternalRelations int              `json:"internal_relations" jsonschema:"relations with both ends in this group"`
}

type GroupSummaryLink struct {
	From   string           `json:"from"`
	To     string           `json:"to"`
	Count  int              `json:"count"`
	ByType []GroupTypeCount `json:"by_type"`
}

type GroupTypeCount struct {
	Type  string `json:"type"`
	Count int    `json:"count"`
}

func (s *Server) groupSummary(ctx context.Context, _ *mcpsdk.CallToolRequest, in GroupSummaryInput) (*mcpsdk.CallToolResult, GroupSummaryOutput, error) {
	if in.Key == "" {
		return nil, GroupSummaryOutput{}, errors.New("key: required, e.g. senhub.location.site")
	}
	g, err := s.graphAt(ctx, in.AsOf)
	if err != nil {
		return nil, GroupSummaryOutput{}, err
	}
	sum := groups.Summarize(g.ListEntities(""), g.ListRelations("", "", ""), groups.Options{
		Key:     in.Key,
		Inherit: !in.NoInherit,
		Include: storedTypes(in.IncludeTypes),
		Exclude: storedTypes(in.ExcludeTypes),
	})
	out := GroupSummaryOutput{
		Key: sum.Key, TotalEntities: sum.TotalEntities, TotalRelations: sum.TotalRelations,
		Groups: make([]GroupSummaryGroup, 0, len(sum.Groups)),
		Links:  make([]GroupSummaryLink, 0, len(sum.Links)),
	}
	for _, gr := range sum.Groups {
		out.Groups = append(out.Groups, GroupSummaryGroup{
			Value: gr.Value, Count: gr.Count, Direct: gr.Direct,
			ByType: groupTypeCounts(gr.ByType), InternalRelations: gr.InternalRelations,
		})
	}
	for _, l := range sum.Links {
		out.Links = append(out.Links, GroupSummaryLink{From: l.From, To: l.To, Count: l.Count, ByType: groupTypeCounts(l.ByType)})
	}
	return nil, out, nil
}

func storedTypes(names []string) map[string]struct{} {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[model.StoredType(n)] = struct{}{}
	}
	return set
}

func groupTypeCounts(in []groups.TypeCount) []GroupTypeCount {
	out := make([]GroupTypeCount, len(in))
	for i, tc := range in {
		out[i] = GroupTypeCount{Type: tc.Type, Count: tc.Count}
	}
	return out
}
