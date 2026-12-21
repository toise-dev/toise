package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/netdiff"
)

// --- change_counts ---

// ChangeCountsInput selects the window, time step and filters for counting
// change events per bucket.
type ChangeCountsInput struct {
	From         string `json:"from" jsonschema:"RFC 3339 start instant of the window (inclusive); required"`
	To           string `json:"to,omitempty" jsonschema:"RFC 3339 end instant of the window (exclusive); defaults to now"`
	Step         string `json:"step" jsonschema:"Go duration of each bucket, minimum 1m (e.g. 5m or 1h); the window must span 1..1000 buckets"`
	Scope        string `json:"scope,omitempty" jsonschema:"count only events from this exact instrumentation scope"`
	EntityType   string `json:"entity_type,omitempty" jsonschema:"count only entity events of this entity type; relation events are counted regardless"`
	RelationType string `json:"relation_type,omitempty" jsonschema:"count only relation events of this relation type; entity events are counted regardless"`
	GroupByScope bool   `json:"group_by_scope,omitempty" jsonschema:"also report totals per instrumentation scope (at most 50 scopes; scopes_truncated flags overflow)"`
}

// ChangeCountTotals is the per-bucket and whole-window event tally.
type ChangeCountTotals struct {
	EntitiesCreated   int `json:"entities_created"`
	EntitiesDeleted   int `json:"entities_deleted"`
	EntitiesChanged   int `json:"entities_changed"`
	EntitiesRecreated int `json:"entities_recreated"`
	RelationsAdded    int `json:"relations_added"`
	RelationsRemoved  int `json:"relations_removed"`
	RelationsChanged  int `json:"relations_changed"`
}

// ChangeCountBucket is one step of the histogram.
type ChangeCountBucket struct {
	Start string `json:"start"`
	End   string `json:"end"`
	ChangeCountTotals
}

// DeleteSourceCount attributes deletions to a source; it never means a human
// deleted anything.
type DeleteSourceCount struct {
	Source string `json:"source"`
	Count  int    `json:"count"`
}

// ScopeChangeCounts is the per-scope tally produced by group_by_scope.
type ScopeChangeCounts struct {
	Scope  string            `json:"scope"`
	Totals ChangeCountTotals `json:"totals"`
}

type ChangeCountsOutput struct {
	Graph           GraphMeta           `json:"graph"`
	From            string              `json:"from"`
	To              string              `json:"to"`
	Step            string              `json:"step"`
	Covered         string              `json:"covered,omitempty"`
	Buckets         []ChangeCountBucket `json:"buckets"`
	Totals          ChangeCountTotals   `json:"totals"`
	DeleteSources   []DeleteSourceCount `json:"delete_sources"`
	Scopes          []ScopeChangeCounts `json:"scopes,omitempty"`
	ScopesTruncated bool                `json:"scopes_truncated"`
}

func (s *Server) changeCounts(ctx context.Context, _ *mcpsdk.CallToolRequest, in ChangeCountsInput) (*mcpsdk.CallToolResult, ChangeCountsOutput, error) {
	if in.From == "" {
		return nil, ChangeCountsOutput{}, fmt.Errorf("from is required: give an RFC 3339 instant")
	}
	from, err := parseOptTime(in.From, "from")
	if err != nil {
		return nil, ChangeCountsOutput{}, err
	}
	to := s.now()
	if in.To != "" {
		to, err = parseOptTime(in.To, "to")
		if err != nil {
			return nil, ChangeCountsOutput{}, err
		}
	}
	step, err := netdiff.ParseStep(in.Step)
	if err != nil {
		return nil, ChangeCountsOutput{}, err
	}
	params := netdiff.CountParams{
		From: from, To: to, Step: step,
		Scope: in.Scope, EntityType: in.EntityType, RelationType: in.RelationType,
		GroupByScope: in.GroupByScope,
	}
	if verr := params.Validate(); verr != nil {
		return nil, ChangeCountsOutput{}, verr
	}
	res, err := netdiff.Count(ctx, s.store, params)
	if err != nil {
		return nil, ChangeCountsOutput{}, err
	}

	out := ChangeCountsOutput{
		Graph:         s.graphMeta(s.graph, ""),
		From:          formatTime(from),
		To:            formatTime(to),
		Step:          step.String(),
		Buckets:       make([]ChangeCountBucket, 0, len(res.Buckets)),
		Totals:        countTotalsOut(res.Totals),
		DeleteSources: make([]DeleteSourceCount, 0, len(res.DeleteSources)),
	}
	for _, b := range res.Buckets {
		out.Buckets = append(out.Buckets, ChangeCountBucket{
			Start: formatTime(b.Start), End: formatTime(b.End),
			ChangeCountTotals: countTotalsOut(b.CountTotals),
		})
	}
	for _, d := range res.DeleteSources {
		out.DeleteSources = append(out.DeleteSources, DeleteSourceCount{Source: d.Source, Count: d.Count})
	}
	if in.GroupByScope {
		out.Scopes = make([]ScopeChangeCounts, 0, len(res.Scopes))
		for _, sc := range res.Scopes {
			out.Scopes = append(out.Scopes, ScopeChangeCounts{Scope: sc.Scope, Totals: countTotalsOut(sc.CountTotals)})
		}
	}
	out.ScopesTruncated = res.ScopesTruncated
	if w := s.horizonWarning(from, to); w != "" {
		out.Covered = w
	}
	return nil, out, nil
}

func countTotalsOut(t netdiff.CountTotals) ChangeCountTotals {
	return ChangeCountTotals{
		EntitiesCreated:   t.EntitiesCreated,
		EntitiesDeleted:   t.EntitiesDeleted,
		EntitiesChanged:   t.EntitiesChanged,
		EntitiesRecreated: t.EntitiesRecreated,
		RelationsAdded:    t.RelationsAdded,
		RelationsRemoved:  t.RelationsRemoved,
		RelationsChanged:  t.RelationsChanged,
	}
}
