package graphql_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	toisemcp "github.com/toise-dev/toise/internal/mcp"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

func parityHost(id string) model.Entity {
	return model.Entity{ID: model.EntityID(id), Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", id)}}
}

func TestChangeCountsGraphQLMCPParity(t *testing.T) {
	ctx := context.Background()

	start := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	base := start
	to := base.Add(1 * time.Hour)

	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	at := func(offset time.Duration) time.Time { return base.Add(offset) }

	events := []model.Event{
		{Entity: &model.EntityEvent{
			EventID:       "e-01-created-a1",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h1"),
			EventTime:     at(0),
			RecordedAt:    at(0),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-02-created-a2",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h2"),
			EventTime:     at(2 * time.Minute),
			RecordedAt:    at(2 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-03-created-b1",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h3"),
			EventTime:     at(3 * time.Minute),
			RecordedAt:    at(3 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-b",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-04-created-noscope",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h4"),
			EventTime:     at(4 * time.Minute),
			RecordedAt:    at(4 * time.Minute),
			SchemaVersion: "1.0",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-05-delete-producer",
			ChangeType:    model.EntityDeleted,
			Entity:        parityHost("h5"),
			EventTime:     at(10 * time.Minute),
			RecordedAt:    at(10 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
			DeleteSource:  "producer",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-06-recreate-h5",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h5"),
			EventTime:     at(11 * time.Minute),
			RecordedAt:    at(11 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-07-delete-liveness",
			ChangeType:    model.EntityDeleted,
			Entity:        parityHost("h6"),
			EventTime:     at(20 * time.Minute),
			RecordedAt:    at(20 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-b",
			DeleteSource:  "liveness_expiry",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-08-attr-updated",
			ChangeType:    model.EntityAttributeUpdated,
			Entity:        parityHost("h1"),
			EventTime:     at(30 * time.Minute),
			RecordedAt:    at(30 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
			ChangedKeys:   []string{"status"},
		}},
		{Relation: &model.RelationEvent{
			EventID:       "e-09-relation-added",
			ChangeType:    model.RelationAdded,
			Relation:      model.Relation{ID: "r1", Type: "runs_on", From: "h1", To: "h3"},
			EventTime:     at(40 * time.Minute),
			RecordedAt:    at(40 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		{Relation: &model.RelationEvent{
			EventID:       "e-10-relation-removed",
			ChangeType:    model.RelationRemoved,
			Relation:      model.Relation{ID: "r1", Type: "runs_on", From: "h1", To: "h3"},
			EventTime:     at(45 * time.Minute),
			RecordedAt:    at(45 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		{Entity: &model.EntityEvent{
			EventID:       "e-11-heartbeat",
			ChangeType:    model.EntityUnchanged,
			Entity:        parityHost("h2"),
			EventTime:     at(50 * time.Minute),
			RecordedAt:    at(50 * time.Minute),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
		// Exactly at the exclusive upper bound: must be excluded.
		{Entity: &model.EntityEvent{
			EventID:       "e-12-at-upper-bound",
			ChangeType:    model.EntityCreated,
			Entity:        parityHost("h7"),
			EventTime:     at(1 * time.Hour),
			RecordedAt:    at(1 * time.Hour),
			SchemaVersion: "1.0",
			Scope:         "collector-a",
		}},
	}
	if aerr := st.Append(events...); aerr != nil {
		t.Fatalf("st.Append: %v", aerr)
	}

	g := projection.New()

	// GraphQL side.
	res := &resolvers.Resolver{Graph: g, Store: st, Now: func() time.Time { return start.Add(2 * time.Hour) }}
	handler := graphql.NewHandler(res, graphql.Config{})
	c := client.New(handler)
	gqlResp, gerr := postCounts(t, c, base.Format(time.RFC3339), to.Format(time.RFC3339), "15m", client.Var("groupByScope", true))
	if gerr != nil {
		t.Fatalf("graphql: %v", gerr)
	}
	gql := gqlResp.ChangeCounts

	// MCP side.
	srv := toisemcp.New(g, st)
	ts := httptest.NewServer(srv.HTTPHandler())
	defer ts.Close()

	cl := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "parity", Version: "0"}, nil)
	sess, err := cl.Connect(ctx, &mcpsdk.StreamableClientTransport{Endpoint: ts.URL}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	defer func() { _ = sess.Close() }()

	callRes, err := sess.CallTool(ctx, &mcpsdk.CallToolParams{
		Name: "change_counts",
		Arguments: map[string]any{
			"from":           base.Format(time.RFC3339),
			"to":             to.Format(time.RFC3339),
			"step":           "15m",
			"group_by_scope": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	type mcpBucket struct {
		Start             string `json:"start"`
		End               string `json:"end"`
		EntitiesCreated   int    `json:"entities_created"`
		EntitiesDeleted   int    `json:"entities_deleted"`
		EntitiesChanged   int    `json:"entities_changed"`
		EntitiesRecreated int    `json:"entities_recreated"`
		RelationsAdded    int    `json:"relations_added"`
		RelationsRemoved  int    `json:"relations_removed"`
		RelationsChanged  int    `json:"relations_changed"`
	}
	type mcpTotals struct {
		EntitiesCreated   int `json:"entities_created"`
		EntitiesDeleted   int `json:"entities_deleted"`
		EntitiesChanged   int `json:"entities_changed"`
		EntitiesRecreated int `json:"entities_recreated"`
		RelationsAdded    int `json:"relations_added"`
		RelationsRemoved  int `json:"relations_removed"`
		RelationsChanged  int `json:"relations_changed"`
	}
	type mcpDeleteSource struct {
		Source string `json:"source"`
		Count  int    `json:"count"`
	}
	type mcpScopeTotals struct {
		EntitiesCreated int `json:"entities_created"`
		RelationsAdded  int `json:"relations_added"`
	}
	type mcpScope struct {
		Scope  string         `json:"scope"`
		Totals mcpScopeTotals `json:"totals"`
	}
	type mcpCounts struct {
		Buckets         []mcpBucket       `json:"buckets"`
		Totals          mcpTotals         `json:"totals"`
		DeleteSources   []mcpDeleteSource `json:"delete_sources"`
		Scopes          []mcpScope        `json:"scopes"`
		ScopesTruncated bool              `json:"scopes_truncated"`
	}

	raw, err := json.Marshal(callRes.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structured content: %v", err)
	}
	var mc mcpCounts
	if err := json.Unmarshal(raw, &mc); err != nil {
		t.Fatalf("unmarshal structured content: %v", err)
	}

	// Bucket count and per-bucket parity.
	if len(gql.Buckets) != 4 {
		t.Fatalf("graphql bucket count = %d, want 4", len(gql.Buckets))
	}
	if len(mc.Buckets) != len(gql.Buckets) {
		t.Fatalf("mcp bucket count = %d, want %d", len(mc.Buckets), len(gql.Buckets))
	}
	for i := range gql.Buckets {
		gb, mb := gql.Buckets[i], mc.Buckets[i]
		if gb.Start != mb.Start || gb.End != mb.End {
			t.Errorf("bucket %d window: graphql [%s,%s) mcp [%s,%s)", i, gb.Start, gb.End, mb.Start, mb.End)
		}
		if gb.EntitiesCreated != mb.EntitiesCreated {
			t.Errorf("bucket %d entities_created: graphql %d mcp %d", i, gb.EntitiesCreated, mb.EntitiesCreated)
		}
		if gb.EntitiesDeleted != mb.EntitiesDeleted {
			t.Errorf("bucket %d entities_deleted: graphql %d mcp %d", i, gb.EntitiesDeleted, mb.EntitiesDeleted)
		}
		if gb.EntitiesChanged != mb.EntitiesChanged {
			t.Errorf("bucket %d entities_changed: graphql %d mcp %d", i, gb.EntitiesChanged, mb.EntitiesChanged)
		}
		if gb.EntitiesRecreated != mb.EntitiesRecreated {
			t.Errorf("bucket %d entities_recreated: graphql %d mcp %d", i, gb.EntitiesRecreated, mb.EntitiesRecreated)
		}
		if gb.RelationsAdded != mb.RelationsAdded {
			t.Errorf("bucket %d relations_added: graphql %d mcp %d", i, gb.RelationsAdded, mb.RelationsAdded)
		}
		if gb.RelationsRemoved != mb.RelationsRemoved {
			t.Errorf("bucket %d relations_removed: graphql %d mcp %d", i, gb.RelationsRemoved, mb.RelationsRemoved)
		}
		if gb.RelationsChanged != mb.RelationsChanged {
			t.Errorf("bucket %d relations_changed: graphql %d mcp %d", i, gb.RelationsChanged, mb.RelationsChanged)
		}
	}

	// Hand-computed absolute bucket values.
	wantBuckets := []ccBucket{
		{EntitiesCreated: 5, EntitiesDeleted: 1, EntitiesChanged: 0, EntitiesRecreated: 1, RelationsAdded: 0, RelationsRemoved: 0, RelationsChanged: 0},
		{EntitiesCreated: 0, EntitiesDeleted: 1, EntitiesChanged: 0, EntitiesRecreated: 0, RelationsAdded: 0, RelationsRemoved: 0, RelationsChanged: 0},
		{EntitiesCreated: 0, EntitiesDeleted: 0, EntitiesChanged: 1, EntitiesRecreated: 0, RelationsAdded: 1, RelationsRemoved: 0, RelationsChanged: 0},
		{EntitiesCreated: 0, EntitiesDeleted: 0, EntitiesChanged: 0, EntitiesRecreated: 0, RelationsAdded: 0, RelationsRemoved: 1, RelationsChanged: 0},
	}
	for i, want := range wantBuckets {
		got := gql.Buckets[i]
		if got.EntitiesCreated != want.EntitiesCreated || got.EntitiesDeleted != want.EntitiesDeleted ||
			got.EntitiesChanged != want.EntitiesChanged || got.EntitiesRecreated != want.EntitiesRecreated ||
			got.RelationsAdded != want.RelationsAdded || got.RelationsRemoved != want.RelationsRemoved ||
			got.RelationsChanged != want.RelationsChanged {
			t.Errorf("bucket %d absolute mismatch: got %+v want %+v", i, got, want)
		}
	}

	// Totals parity and absolute values.
	if gql.Totals != CCTotals(mc.Totals) {
		t.Errorf("totals: graphql %+v mcp %+v", gql.Totals, mc.Totals)
	}
	wantTotals := CCTotals{
		EntitiesCreated:   5,
		EntitiesDeleted:   2,
		EntitiesChanged:   1,
		EntitiesRecreated: 1,
		RelationsAdded:    1,
		RelationsRemoved:  1,
		RelationsChanged:  0,
	}
	if gql.Totals != wantTotals {
		t.Errorf("absolute totals: got %+v want %+v", gql.Totals, wantTotals)
	}

	// Delete sources parity and absolute values.
	if len(gql.DeleteSources) != 4 {
		t.Errorf("graphql delete_sources rows = %d, want 4", len(gql.DeleteSources))
	}
	if len(mc.DeleteSources) != len(gql.DeleteSources) {
		t.Errorf("mcp delete_sources rows = %d, want %d", len(mc.DeleteSources), len(gql.DeleteSources))
	}
	for i := range gql.DeleteSources {
		if mcpDeleteSource(gql.DeleteSources[i]) != mc.DeleteSources[i] {
			t.Errorf("delete_sources[%d]: graphql %+v mcp %+v", i, gql.DeleteSources[i], mc.DeleteSources[i])
		}
	}
	gqlDeletes := map[string]int{}
	for _, ds := range gql.DeleteSources {
		gqlDeletes[ds.Source] = ds.Count
	}
	if got := gqlDeletes["producer"]; got != 1 {
		t.Errorf("delete source producer count = %d, want 1", got)
	}
	if got := gqlDeletes["liveness_expiry"]; got != 1 {
		t.Errorf("delete source liveness_expiry count = %d, want 1", got)
	}

	// Scope list parity (order included) and absolute numbers.
	if len(gql.Scopes) != len(mc.Scopes) {
		t.Fatalf("scope list length: graphql %d mcp %d", len(gql.Scopes), len(mc.Scopes))
	}
	for i := range gql.Scopes {
		if gql.Scopes[i].Scope != mc.Scopes[i].Scope || gql.Scopes[i].Totals.EntitiesCreated != mc.Scopes[i].Totals.EntitiesCreated || gql.Scopes[i].Totals.RelationsAdded != mc.Scopes[i].Totals.RelationsAdded {
			t.Errorf("scopes[%d]: graphql %+v mcp %+v", i, gql.Scopes[i], mc.Scopes[i])
		}
	}
	if gql.ScopesTruncated != mc.ScopesTruncated {
		t.Errorf("scopes_truncated: graphql %v mcp %v", gql.ScopesTruncated, mc.ScopesTruncated)
	}
	if len(gql.Scopes) != 3 {
		t.Errorf("scope count = %d, want 3", len(gql.Scopes))
	}
	wantScopes := map[string]mcpScopeTotals{
		"collector-a": {EntitiesCreated: 3, RelationsAdded: 1},
		"collector-b": {EntitiesCreated: 1, RelationsAdded: 0},
		"":            {EntitiesCreated: 1, RelationsAdded: 0},
	}
	for _, sc := range gql.Scopes {
		want, ok := wantScopes[sc.Scope]
		if !ok {
			t.Errorf("unexpected scope %q in scope list", sc.Scope)
			continue
		}
		if mcpScopeTotals(sc.Totals) != want {
			t.Errorf("scope %q totals: got %+v want %+v", sc.Scope, sc.Totals, want)
		}
	}
}
