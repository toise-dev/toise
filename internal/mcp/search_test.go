package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func newSearchGraph(t *testing.T) (*projection.Graph, map[model.EntityID]model.Entity) {
	t.Helper()
	g := projection.New()
	host := func(eventID, id, hostID, name string) model.Event {
		return model.Event{Entity: &model.EntityEvent{
			EventID:    eventID,
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:         model.EntityID(id),
				Type:       model.TypeHost,
				Identity:   []model.KeyValue{{Key: "host.id", Value: model.StringValue(hostID)}},
				Attributes: []model.KeyValue{{Key: "host.name", Value: model.StringValue(name)}},
			},
		}}
	}
	for _, ev := range []model.Event{
		host("e1", "01A", "h1", "web01"),
		host("e2", "01B", "h2", "web02"),
		host("e3", "01C", "h3", "db01"),
		host("e4", "01D", "h4", "café-01"),
		host("e5", "01E", "h5", "web99"),
		{Entity: &model.EntityEvent{
			EventID:    "e6",
			ChangeType: model.EntityDeleted,
			Entity: model.Entity{
				ID:       "01E",
				Type:     model.TypeHost,
				Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("h5")}},
			},
		}},
		{Entity: &model.EntityEvent{
			EventID:    "e7",
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:       "01F",
				Type:     model.TypeServiceInstance,
				Identity: []model.KeyValue{{Key: "service.instance.id", Value: model.StringValue("svc-globex-01")}},
			},
		}},
	} {
		g.Apply(ev)
	}
	ents := map[model.EntityID]model.Entity{}
	for _, e := range g.ListEntities("") {
		ents[e.ID] = e
	}
	if len(ents) != 5 {
		t.Fatalf("fixture graph has %d live entities, want 5 (web99 must be deleted)", len(ents))
	}
	return g, ents
}

func assertSearchHit(t *testing.T, h SearchHit, wantID string, wantRank int, wantOn string, ents map[model.EntityID]model.Entity) {
	t.Helper()
	if h.Entity.ID != wantID {
		t.Errorf("hit entity ID = %q, want %q", h.Entity.ID, wantID)
	}
	if h.Rank != wantRank {
		t.Errorf("hit %s rank = %d, want %d", wantID, h.Rank, wantRank)
	}
	if h.MatchedOn != wantOn {
		t.Errorf("hit %s matched_on = %q, want %q", wantID, h.MatchedOn, wantOn)
	}
	e := ents[model.EntityID(wantID)]
	if h.Entity.IdentityFingerprint != e.IdentityHash() {
		t.Errorf("hit %s fingerprint = %q, want %q", wantID, h.Entity.IdentityFingerprint, e.IdentityHash())
	}
	if h.Entity.Type != e.Type {
		t.Errorf("hit %s type = %q, want %q", wantID, h.Entity.Type, e.Type)
	}
	if h.Entity.DisplayName != model.DisplayName(e) {
		t.Errorf("hit %s display name = %q, want %q", wantID, h.Entity.DisplayName, model.DisplayName(e))
	}
}

func TestSearchEntitiesRankingAndOrder(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "web"})
	if err != nil {
		t.Fatalf("search web: %v", err)
	}
	if out.Total != 2 || len(out.Hits) != 2 {
		t.Fatalf("search web: total %d, hits %d, want 2 and 2 (deleted web99 must not match)", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01A", 1, "display_name", ents)
	assertSearchHit(t, out.Hits[1], "01B", 1, "display_name", ents)
	if out.Truncated || out.Truncation != "" || out.NoMatch != "" {
		t.Fatalf("complete answer got truncated=%v truncation=%q no_match=%q", out.Truncated, out.Truncation, out.NoMatch)
	}
}

func TestSearchEntitiesExactMatchTrimsAndFoldsCase(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "  WEB01 "})
	if err != nil {
		t.Fatalf("search WEB01: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search WEB01: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01A", 0, "display_name", ents)
}

func TestSearchEntitiesNonASCIINameCaseFold(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "CAFÉ"})
	if err != nil {
		t.Fatalf("search CAFÉ: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search CAFÉ: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01D", 1, "display_name", ents)
	if out.Hits[0].Entity.DisplayName != "café-01" {
		t.Fatalf("display name = %q, want café-01", out.Hits[0].Entity.DisplayName)
	}
}

func TestSearchEntitiesSubstringRankOrder(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "b0"})
	if err != nil {
		t.Fatalf("search b0: %v", err)
	}
	if out.Total != 3 || len(out.Hits) != 3 {
		t.Fatalf("search b0: total %d, hits %d, want 3 and 3", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01C", 2, "display_name", ents)
	assertSearchHit(t, out.Hits[1], "01A", 2, "display_name", ents)
	assertSearchHit(t, out.Hits[2], "01B", 2, "display_name", ents)
}

func TestSearchEntitiesIdentityValue(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "h1"})
	if err != nil {
		t.Fatalf("search h1: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search h1: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01A", 0, model.PublicKey(model.TypeHost, "host.id"), ents)
}

func TestSearchEntitiesFingerprint(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	fp := strings.ToLower(ents["01A"].IdentityHash())
	if len(fp) < 8 {
		t.Fatalf("fixture fingerprint too short: %q", fp)
	}
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: fp})
	if err != nil {
		t.Fatalf("search full fingerprint: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search full fingerprint: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01A", 0, "identity_fingerprint", ents)

	_, out, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: fp[:8]})
	if err != nil {
		t.Fatalf("search fingerprint prefix: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search fingerprint prefix: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01A", 1, "identity_fingerprint", ents)
}

func TestSearchEntitiesTruncation(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "01", Types: []string{"host"}, Limit: 2})
	if err != nil {
		t.Fatalf("search 01 limit 2: %v", err)
	}
	if out.Total != 3 {
		t.Fatalf("total = %d, want 3", out.Total)
	}
	if len(out.Hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01D", 2, "display_name", ents)
	assertSearchHit(t, out.Hits[1], "01C", 2, "display_name", ents)
	if !out.Truncated {
		t.Fatal("truncated = false, want true")
	}
	wantTruncation := "2 of 3 returned; this search has no paging: narrow the text or pass types"
	if out.Truncation != wantTruncation {
		t.Fatalf("truncation = %q, want %q", out.Truncation, wantTruncation)
	}
	if out.NoMatch != "" {
		t.Fatalf("no_match = %q, want empty on a matching answer", out.NoMatch)
	}

	_, out, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "01", Types: []string{"host"}})
	if err != nil {
		t.Fatalf("search 01 default limit: %v", err)
	}
	if out.Total != 3 || len(out.Hits) != 3 {
		t.Fatalf("default limit: total %d, hits %d, want 3 and 3", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01D", 2, "display_name", ents)
	assertSearchHit(t, out.Hits[1], "01C", 2, "display_name", ents)
	assertSearchHit(t, out.Hits[2], "01A", 2, "display_name", ents)
	if out.Truncated || out.Truncation != "" || out.NoMatch != "" {
		t.Fatalf("complete answer got truncated=%v truncation=%q no_match=%q", out.Truncated, out.Truncation, out.NoMatch)
	}
}

func TestSearchEntitiesNoMatch(t *testing.T) {
	g, _ := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "zz"})
	if err != nil {
		t.Fatalf("search zz: %v", err)
	}
	if out.Total != 0 {
		t.Fatalf("total = %d, want 0", out.Total)
	}
	if out.Hits == nil || len(out.Hits) != 0 {
		t.Fatalf("hits = %v, want non-nil empty", out.Hits)
	}
	if out.NoMatch == "" {
		t.Fatal("no_match is empty on a zero-result answer")
	}
	if out.Truncated || out.Truncation != "" {
		t.Fatalf("zero-result answer got truncated=%v truncation=%q", out.Truncated, out.Truncation)
	}
}

func TestSearchEntitiesTypeFilter(t *testing.T) {
	g, ents := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "globex"})
	if err != nil {
		t.Fatalf("search globex all types: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search globex all types: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01F", 2, model.PublicKey(model.TypeServiceInstance, "service.instance.id"), ents)

	_, out, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "globex", Types: []string{"host"}})
	if err != nil {
		t.Fatalf("search globex hosts only: %v", err)
	}
	if out.Total != 0 || len(out.Hits) != 0 {
		t.Fatalf("search globex hosts only: total %d, hits %d, want 0 and 0", out.Total, len(out.Hits))
	}
	if out.NoMatch == "" {
		t.Fatal("no_match is empty on a type-filtered zero-result answer")
	}

	_, out, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "globex", Types: []string{model.TypeServiceInstance}})
	if err != nil {
		t.Fatalf("search globex service instances only: %v", err)
	}
	if out.Total != 1 || len(out.Hits) != 1 {
		t.Fatalf("search globex service instances only: total %d, hits %d, want 1 and 1", out.Total, len(out.Hits))
	}
	assertSearchHit(t, out.Hits[0], "01F", 2, model.PublicKey(model.TypeServiceInstance, "service.instance.id"), ents)
}

func TestSearchEntitiesUnknownType(t *testing.T) {
	g, _ := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, out, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "web", Types: []string{"widget"}})
	if err != nil {
		t.Fatalf("search with unknown type: %v", err)
	}
	if out.Total != 0 || len(out.Hits) != 0 {
		t.Fatalf("unknown type: total %d, hits %d, want 0 and 0", out.Total, len(out.Hits))
	}
	if out.NoMatch == "" {
		t.Fatal("no_match is empty on an unknown-type answer")
	}
}

func TestSearchEntitiesInputBounds(t *testing.T) {
	g, _ := newSearchGraph(t)
	s := New(g, &fakeStore{})
	_, _, err := s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "a"})
	if err == nil || !strings.Contains(err.Error(), "2 to 128") {
		t.Fatalf("1-character text: err = %v, want an error stating the 2 to 128 rule", err)
	}
	_, _, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "web", Limit: 51})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("limit 51: err = %v, want a limit error", err)
	}
	_, _, err = s.searchEntities(context.Background(), nil, SearchEntitiesInput{Text: "web", Limit: -1})
	if err == nil {
		t.Fatal("limit -1: err = nil, want an error")
	}
}

func TestSearchEntitiesOverHTTP(t *testing.T) {
	g, ents := newSearchGraph(t)
	srv := httptest.NewServer(New(g, &fakeStore{}).HTTPHandler())
	t.Cleanup(srv.Close)

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "search-transport-test", Version: "0"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{Endpoint: srv.URL}, nil)
	if err != nil {
		t.Fatalf("connect over streamable http: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	listed := false
	for _, tl := range tools.Tools {
		if tl.Name == "search_entities" {
			listed = true
		}
	}
	if !listed {
		t.Fatal("search_entities not listed by the server")
	}

	res, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_entities", Arguments: map[string]any{"text": "web"}})
	if err != nil {
		t.Fatalf("call search_entities: %v", err)
	}
	if res.IsError {
		t.Fatalf("search_entities returned a tool error")
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var out SearchEntitiesOutput
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal structured content: %v", err)
	}
	if out.Total != 2 || len(out.Hits) != 2 {
		t.Fatalf("over http: total %d, hits %d, want 2 and 2", out.Total, len(out.Hits))
	}
	if out.Hits[0].Entity.ID != "01A" || out.Hits[0].MatchedOn != "display_name" || out.Hits[0].Rank != 1 {
		t.Fatalf("over http: first hit = %+v, want 01A display_name rank 1", out.Hits[0])
	}
	if out.Hits[1].Entity.ID != "01B" {
		t.Fatalf("over http: second hit ID = %q, want 01B", out.Hits[1].Entity.ID)
	}
	if out.Hits[0].Entity.IdentityFingerprint != ents["01A"].IdentityHash() {
		t.Fatalf("over http: fingerprint = %q, want %q", out.Hits[0].Entity.IdentityFingerprint, ents["01A"].IdentityHash())
	}
	if out.Hits[0].Entity.Type != model.TypeHost || out.Hits[0].Entity.DisplayName != "web01" {
		t.Fatalf("over http: entity shape = %+v", out.Hits[0].Entity)
	}
	if out.Truncated || out.Truncation != "" || out.NoMatch != "" {
		t.Fatalf("over http: truncated=%v truncation=%q no_match=%q", out.Truncated, out.Truncation, out.NoMatch)
	}

	res, err = session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "search_entities", Arguments: map[string]any{"text": "a"}})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatal("1-character text over http: expected an error result")
	}
}
