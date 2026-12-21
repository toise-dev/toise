package mcp

import (
	"context"
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func parityHost(id, name string) model.Entity {
	return model.Entity{
		ID:       model.EntityID(id),
		Type:     model.TypeHost,
		Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(id)}},
		Attributes: []model.KeyValue{
			{Key: "host.name", Value: model.StringValue(name)},
		},
	}
}

func parityApply(g *projection.Graph, e model.Entity) {
	g.Apply(model.Event{Entity: &model.EntityEvent{
		EventID:    string(e.ID) + "-created",
		ChangeType: model.EntityCreated,
		Entity:     e,
	}})
}

func TestSearchParityBetweenMCPAndGraphQL(t *testing.T) {
	ctx := context.Background()
	g := projection.New()

	web01 := parityHost("e1", "web01")
	web02 := parityHost("e2", "web02")
	web01Upper := parityHost("e3", "WEB01")
	cafe := parityHost("e4", "café")
	db := parityHost("e5", "globex-db-01")
	mail := model.Entity{
		ID:       "e7",
		Type:     model.TypeHost,
		Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("fp-only-9911")}},
		Attributes: []model.KeyValue{
			{Key: "host.name", Value: model.StringValue("mail01")},
		},
	}
	si := model.Entity{
		ID:       "e6",
		Type:     model.TypeServiceInstance,
		Identity: []model.KeyValue{{Key: "service.instance.id", Value: model.StringValue("si-acme-77")}},
	}
	alpha := parityHost("e8", "alpha")
	alphaBeta := parityHost("e9", "alpha-beta")

	for _, e := range []model.Entity{web01, web02, web01Upper, cafe, db, si, mail, alpha, alphaBeta} {
		parityApply(g, e)
	}

	fingerprint := web01.IdentityHash()[:8]

	s := New(g, &fakeStore{})
	c := client.New(graphql.NewHandler(&resolvers.Resolver{Graph: g}, graphql.Config{}))

	const qText = `query($t:String!){searchEntities(text:$t){hits{entity{id} matchedOn rank} total truncated}}`
	const qTypes = `query($t:String!,$ty:[String!]){searchEntities(text:$t,types:$ty){hits{entity{id} matchedOn rank} total truncated}}`
	const qFull = `query($t:String!,$ty:[String!],$f:Int){searchEntities(text:$t,types:$ty,first:$f){hits{entity{id} matchedOn rank} total truncated}}`

	type gqlHit struct {
		Entity struct {
			ID string `json:"id"`
		} `json:"entity"`
		MatchedOn string `json:"matchedOn"`
		Rank      int    `json:"rank"`
	}
	type gqlResult struct {
		Hits      []gqlHit `json:"hits"`
		Total     int      `json:"total"`
		Truncated bool     `json:"truncated"`
	}

	truncated := true

	type pquery struct {
		name          string
		text          string
		types         []string
		limit         int
		wantFirst     string
		wantContain   []string
		wantTotal     int
		wantTruncated *bool
		wantNone      bool
	}

	queries := []pquery{
		{name: "exact name", text: "web01", wantFirst: "e3", wantContain: []string{"e1", "e3"}},
		{name: "prefix", text: "web", wantContain: []string{"e1", "e2", "e3"}, wantTotal: 3},
		{name: "substring", text: "eb0", wantContain: []string{"e1", "e2", "e3"}},
		{name: "non-ascii", text: "caf", wantFirst: "e4", wantContain: []string{"e4"}},
		{name: "fingerprint prefix", text: fingerprint, wantContain: []string{"e1"}},
		{name: "identity value only", text: "fp-only", wantContain: []string{"e7"}},
		{name: "service instance identity", text: "si-acme", wantFirst: "e6", wantContain: []string{"e6"}},
		{name: "multiple ranks", text: "alpha", wantFirst: "e8", wantContain: []string{"e8", "e9"}, wantTotal: 2},
		{name: "types filter", text: "si-acme", types: []string{"host"}, wantNone: true},
		{name: "limit", text: "web", types: []string{"host"}, limit: 2, wantTotal: 3, wantTruncated: &truncated},
		{name: "no match", text: "zzzznope", wantNone: true},
	}

	runMCP := func(q pquery) SearchEntitiesOutput {
		t.Helper()
		in := SearchEntitiesInput{Text: q.text, Types: q.types, Limit: q.limit}
		_, out, err := s.searchEntities(ctx, nil, in)
		if err != nil {
			t.Fatalf("%s: mcp searchEntities: %v", q.name, err)
		}
		return out
	}

	runGQL := func(q pquery) gqlResult {
		t.Helper()
		var resp struct {
			SearchEntities gqlResult `json:"searchEntities"`
		}
		queryStr := qText
		vars := []client.Option{client.Var("t", q.text)}
		if q.types != nil {
			queryStr = qTypes
			vars = append(vars, client.Var("ty", q.types))
		}
		if q.limit > 0 {
			queryStr = qFull
			vars = append(vars, client.Var("f", q.limit))
		}
		c.MustPost(queryStr, &resp, vars...)
		return resp.SearchEntities
	}

	anyHits := false
	for _, q := range queries {
		mcpOut := runMCP(q)
		gqlOut := runGQL(q)

		if len(mcpOut.Hits) > 0 {
			anyHits = true
		}

		if mcpOut.Total != gqlOut.Total {
			t.Errorf("%s: total: mcp=%d graphql=%d", q.name, mcpOut.Total, gqlOut.Total)
		}
		if mcpOut.Truncated != gqlOut.Truncated {
			t.Errorf("%s: truncated: mcp=%v graphql=%v", q.name, mcpOut.Truncated, gqlOut.Truncated)
		}
		if len(mcpOut.Hits) != len(gqlOut.Hits) {
			t.Errorf("%s: hit count: mcp=%d graphql=%d", q.name, len(mcpOut.Hits), len(gqlOut.Hits))
			continue
		}
		for i := range mcpOut.Hits {
			mh := mcpOut.Hits[i]
			gh := gqlOut.Hits[i]
			if mh.Entity.ID != gh.Entity.ID {
				t.Errorf("%s: hit %d id: mcp=%s graphql=%s", q.name, i, mh.Entity.ID, gh.Entity.ID)
			}
			if mh.MatchedOn != gh.MatchedOn {
				t.Errorf("%s: hit %d matchedOn: mcp=%q graphql=%q", q.name, i, mh.MatchedOn, gh.MatchedOn)
			}
			if mh.Rank != gh.Rank {
				t.Errorf("%s: hit %d rank: mcp=%d graphql=%d", q.name, i, mh.Rank, gh.Rank)
			}
		}

		if q.wantTotal > 0 && mcpOut.Total != q.wantTotal {
			t.Errorf("%s: total: got %d want %d", q.name, mcpOut.Total, q.wantTotal)
		}
		if q.wantNone && (len(mcpOut.Hits) != 0 || mcpOut.Total != 0) {
			t.Errorf("%s: expected no hits, got %d", q.name, len(mcpOut.Hits))
		}
		if q.limit > 0 && len(mcpOut.Hits) != q.limit {
			t.Errorf("%s: expected %d hits, got %d", q.name, q.limit, len(mcpOut.Hits))
		}
		if q.wantTruncated != nil && mcpOut.Truncated != *q.wantTruncated {
			t.Errorf("%s: truncated: got %v want %v", q.name, mcpOut.Truncated, *q.wantTruncated)
		}
		if q.wantFirst != "" {
			if len(mcpOut.Hits) == 0 {
				t.Errorf("%s: expected hits, got none", q.name)
			} else if mcpOut.Hits[0].Entity.ID != q.wantFirst {
				t.Errorf("%s: first hit: got %s want %s", q.name, mcpOut.Hits[0].Entity.ID, q.wantFirst)
			}
		}
		for _, id := range q.wantContain {
			found := false
			for _, h := range mcpOut.Hits {
				if h.Entity.ID == id {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("%s: expected id %s in hits", q.name, id)
			}
		}
	}

	if !anyHits {
		t.Fatal("every query returned zero hits on both surfaces; search is broken")
	}
}
