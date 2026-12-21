package graphql_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

const searchQuery = `query($text: String!, $types: [String!], $first: Int) {
	searchEntities(text: $text, types: $types, first: $first) {
		hits {
			entity {
				id
				displayName
				type
				identityFingerprint
			}
			matchedOn
			rank
		}
		total
		truncated
	}
}`

type searchEntityGQL struct {
	ID                  string `json:"id"`
	DisplayName         string `json:"displayName"`
	Type                string `json:"type"`
	IdentityFingerprint string `json:"identityFingerprint"`
}

type searchHitGQL struct {
	Entity    searchEntityGQL `json:"entity"`
	MatchedOn string          `json:"matchedOn"`
	Rank      int             `json:"rank"`
}

type searchResultGQL struct {
	Hits      []searchHitGQL `json:"hits"`
	Total     int            `json:"total"`
	Truncated bool           `json:"truncated"`
}

func searchSetup(t *testing.T, events ...model.Event) (*projection.Graph, *client.Client) {
	t.Helper()
	g := projection.New()
	for _, ev := range events {
		g.Apply(ev)
	}
	c := client.New(graphql.NewHandler(&resolvers.Resolver{Graph: g}, graphql.Config{}))
	return g, c
}

func searchHostEvent(eventID, id, hostID, name string) model.Event {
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

func searchServiceEvent(eventID, id, instID string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		EventID:    eventID,
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:       model.EntityID(id),
			Type:     model.TypeServiceInstance,
			Identity: []model.KeyValue{{Key: "service.instance.id", Value: model.StringValue(instID)}},
		},
	}}
}

func searchRun(t *testing.T, c *client.Client, text string, types []string, first *int) (searchResultGQL, error) {
	t.Helper()
	var resp struct {
		SearchEntities searchResultGQL `json:"searchEntities"`
	}
	err := c.Post(searchQuery, &resp,
		client.Var("text", text),
		client.Var("types", types),
		client.Var("first", first),
	)
	return resp.SearchEntities, err
}

func TestSearchRanksMatches(t *testing.T) {
	_, c := searchSetup(t,
		searchHostEvent("e1", "01", "h1", "web"),
		searchHostEvent("e2", "02", "h2", "web01"),
		searchHostEvent("e3", "03", "h3", "acme-web"),
		searchHostEvent("e4", "04", "h4", "globex"),
	)

	res, err := searchRun(t, c, "web", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := []struct {
		id        string
		matchedOn string
		rank      int
	}{
		{"01", "display_name", 0},
		{"02", "display_name", 1},
		{"03", "display_name", 2},
	}
	if len(res.Hits) != len(want) {
		t.Fatalf("len(hits) = %d, want %d (hits = %+v)", len(res.Hits), len(want), res.Hits)
	}
	for i, w := range want {
		got := res.Hits[i]
		if got.Entity.ID != w.id || got.MatchedOn != w.matchedOn || got.Rank != w.rank {
			t.Fatalf("hit %d = {id %s matchedOn %s rank %d}, want {id %s matchedOn %s rank %d}",
				i, got.Entity.ID, got.MatchedOn, got.Rank, w.id, w.matchedOn, w.rank)
		}
	}
	if res.Total != len(want) || res.Truncated {
		t.Fatalf("total = %d truncated = %v, want %d false", res.Total, res.Truncated, len(want))
	}
}

func TestSearchIdentityMatchedOn(t *testing.T) {
	_, c := searchSetup(t, searchHostEvent("e1", "05", "web9", "globex"))

	res, err := searchRun(t, c, "web9", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 1 || len(res.Hits) != 1 {
		t.Fatalf("total = %d len(hits) = %d, want 1 1", res.Total, len(res.Hits))
	}
	h := res.Hits[0]
	wantKey := model.PublicKey(model.TypeHost, "host.id")
	if h.Entity.ID != "05" || h.MatchedOn != wantKey || h.Rank != 0 {
		t.Fatalf("hit = {id %s matchedOn %s rank %d}, want {id 05 matchedOn %s rank 0}",
			h.Entity.ID, h.MatchedOn, h.Rank, wantKey)
	}
}

func TestSearchFingerprintMatch(t *testing.T) {
	g, c := searchSetup(t, searchHostEvent("e1", "06", "q7", "globex"))

	var fp string
	for _, e := range g.ListEntities("") {
		if e.ID == "06" {
			fp = strings.ToLower(e.IdentityHash())
		}
	}
	if len(fp) < 8 {
		t.Fatalf("fingerprint %q too short to prefix-search", fp)
	}

	res, err := searchRun(t, c, fp[:6], []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 1 || len(res.Hits) != 1 {
		t.Fatalf("total = %d len(hits) = %d, want 1 1", res.Total, len(res.Hits))
	}
	h := res.Hits[0]
	if h.Entity.ID != "06" || h.MatchedOn != "identity_fingerprint" || h.Rank != 1 {
		t.Fatalf("hit = {id %s matchedOn %s rank %d}, want {id 06 matchedOn identity_fingerprint rank 1}",
			h.Entity.ID, h.MatchedOn, h.Rank)
	}
}

func TestSearchFirstTruncates(t *testing.T) {
	_, c := searchSetup(t,
		searchHostEvent("e1", "w0", "hw0", "web00"),
		searchHostEvent("e2", "w1", "hw1", "web01"),
		searchHostEvent("e3", "w2", "hw2", "web02"),
	)

	first := 1
	res, err := searchRun(t, c, "web", []string{}, &first)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 3 || !res.Truncated || len(res.Hits) != 1 {
		t.Fatalf("total = %d truncated = %v len(hits) = %d, want 3 true 1", res.Total, res.Truncated, len(res.Hits))
	}
	h := res.Hits[0]
	if h.Entity.ID != "w0" || h.Entity.DisplayName != "web00" || h.MatchedOn != "display_name" || h.Rank != 1 {
		t.Fatalf("hit = %+v, want {id w0 displayName web00 matchedOn display_name rank 1}", h)
	}
}

func TestSearchTypesFilter(t *testing.T) {
	_, c := searchSetup(t,
		searchHostEvent("e1", "t1", "h1", "web01"),
		searchServiceEvent("e2", "t2", "web9"),
	)

	res, err := searchRun(t, c, "web", []string{"host"}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 1 || len(res.Hits) != 1 {
		t.Fatalf("host filter: total = %d len(hits) = %d, want 1 1", res.Total, len(res.Hits))
	}
	h := res.Hits[0]
	if h.Entity.ID != "t1" || h.Entity.Type != "host" {
		t.Fatalf("host filter hit = {id %s type %s}, want {id t1 type host}", h.Entity.ID, h.Entity.Type)
	}

	res, err = searchRun(t, c, "web", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	ids := map[string]bool{}
	for _, hit := range res.Hits {
		ids[hit.Entity.ID] = true
	}
	if res.Total != 2 || len(res.Hits) != 2 || !ids["t1"] || !ids["t2"] {
		t.Fatalf("no filter: total = %d hits = %+v, want both t1 and t2", res.Total, res.Hits)
	}

	res, err = searchRun(t, c, "web", []string{"nosuchtype"}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 0 || len(res.Hits) != 0 {
		t.Fatalf("unknown type: total = %d len(hits) = %d, want 0 0", res.Total, len(res.Hits))
	}
}

func TestSearchDefaultFirst(t *testing.T) {
	events := make([]model.Event, 0, 25)
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("d%02d", i)
		events = append(events, searchHostEvent(fmt.Sprintf("e%d", i), id, fmt.Sprintf("h%02d", i), fmt.Sprintf("web%02d", i)))
	}
	_, c := searchSetup(t, events...)

	res, err := searchRun(t, c, "web", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 25 {
		t.Fatalf("total = %d, want 25", res.Total)
	}
	if !res.Truncated {
		t.Fatalf("truncated = false, want true")
	}
	if len(res.Hits) != 20 {
		t.Fatalf("len(hits) = %d, want 20", len(res.Hits))
	}
	if res.Hits[0].Entity.ID != "d00" || res.Hits[0].Entity.DisplayName != "web00" {
		t.Fatalf("hits[0] = {id %s displayName %s}, want {id d00 displayName web00}",
			res.Hits[0].Entity.ID, res.Hits[0].Entity.DisplayName)
	}
	if res.Hits[19].Entity.ID != "d19" || res.Hits[19].Entity.DisplayName != "web19" {
		t.Fatalf("hits[19] = {id %s displayName %s}, want {id d19 displayName web19}",
			res.Hits[19].Entity.ID, res.Hits[19].Entity.DisplayName)
	}
}

func TestSearchValidation(t *testing.T) {
	_, c := searchSetup(t, searchHostEvent("e1", "v1", "h1", "web01"))

	_, err := searchRun(t, c, "w", []string{}, nil)
	if err == nil || !strings.Contains(err.Error(), "2 to 128") {
		t.Fatalf("err = %v, want text length rule", err)
	}

	first := 0
	_, err = searchRun(t, c, "web", []string{}, &first)
	if err == nil || !strings.Contains(err.Error(), "1 and 50") {
		t.Fatalf("err = %v, want first bounds rule", err)
	}

	first = 51
	_, err = searchRun(t, c, "web", []string{}, &first)
	if err == nil || !strings.Contains(err.Error(), "1 and 50") {
		t.Fatalf("err = %v, want first bounds rule", err)
	}
}

func TestSearchNonASCII(t *testing.T) {
	_, c := searchSetup(t, searchHostEvent("e1", "n1", "hn1", "Grüße"))

	res, err := searchRun(t, c, "GRÜ", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 1 || len(res.Hits) != 1 {
		t.Fatalf("total = %d len(hits) = %d, want 1 1", res.Total, len(res.Hits))
	}
	h := res.Hits[0]
	if h.Entity.ID != "n1" || h.MatchedOn != "display_name" || h.Rank != 1 {
		t.Fatalf("hit = {id %s matchedOn %s rank %d}, want {id n1 matchedOn display_name rank 1}",
			h.Entity.ID, h.MatchedOn, h.Rank)
	}

	res, err = searchRun(t, c, "grüße", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 1 || res.Hits[0].Entity.ID != "n1" || res.Hits[0].Rank != 0 {
		t.Fatalf("total = %d hit = %+v, want exact rank 0 for n1", res.Total, res.Hits[0])
	}
}

func TestSearchNoMatches(t *testing.T) {
	_, c := searchSetup(t,
		searchHostEvent("e1", "z1", "h1", "web01"),
		searchHostEvent("e2", "z2", "h2", "web02"),
	)

	res, err := searchRun(t, c, "zzqq", []string{}, nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res.Total != 0 || res.Truncated {
		t.Fatalf("total = %d truncated = %v, want 0 false", res.Total, res.Truncated)
	}
	if res.Hits == nil {
		t.Fatalf("hits = nil, want empty non-null list")
	}
	if len(res.Hits) != 0 {
		t.Fatalf("len(hits) = %d, want 0", len(res.Hits))
	}
}
