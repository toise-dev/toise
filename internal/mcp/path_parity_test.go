package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

var parityT0 = time.Unix(1_700_000_000, 0).UTC()

func pkv(k, v string) model.KeyValue { return model.KeyValue{Key: k, Value: model.StringValue(v)} }

const parityQuery = `query($from:ID!,$to:ID!,$rel:String){
	path(from:$from,to:$to,relationType:$rel){
		reachable hops
		path{ entity{ id } viaRelation direction }
		convergences{ id } convergenceTotal convergenceNote
	}
}`

type parityResp struct {
	Path *struct {
		Reachable bool
		Hops      int
		Path      []struct {
			Entity      struct{ ID string }
			ViaRelation *string
			Direction   *string
		}
		Convergences     []struct{ ID string }
		ConvergenceTotal int
		ConvergenceNote  *string
	}
}

// parityStack builds one real graph and exposes it over both surfaces:
//
//	ha <-runs_on- proc(pid=100)          ha <-same_as(0.95)- ha-alias
//	ha <-runs_on- svc-a -depends_on-> ep <-depends_on- svc-b -runs_on-> hb
func parityStack(t *testing.T) (*Server, *client.Client) {
	t.Helper()
	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return parityT0 }))

	epIdentity := []model.KeyValue{
		pkv("server.address", "217.182.253.243"),
		{Key: "server.port", Value: model.IntValue(9000)},
		pkv("network.transport", "tcp"),
	}
	for _, e := range []change.EntityObservation{
		{Type: model.TypeHost, Identity: []model.KeyValue{pkv("host.id", "ha")}, EventTime: parityT0},
		{Type: model.TypeHost, Identity: []model.KeyValue{pkv("host.id", "hb")}, EventTime: parityT0},
		{Type: model.TypeHost, Identity: []model.KeyValue{pkv("host.id", "ha-alias")}, EventTime: parityT0},
		{Type: model.TypeProcess, Identity: []model.KeyValue{pkv("pid", "100")}, EventTime: parityT0},
		{Type: "service.instance", Identity: []model.KeyValue{pkv("service.instance.id", "svc-a")}, EventTime: parityT0},
		{Type: "service.instance", Identity: []model.KeyValue{pkv("service.instance.id", "svc-b")}, EventTime: parityT0},
		{Type: "network.endpoint", Identity: epIdentity, EventTime: parityT0},
	} {
		if _, err := eng.ObserveEntity(e); err != nil {
			t.Fatalf("observe %s: %v", e.Type, err)
		}
	}
	rel := func(typ string, from, to change.EndpointRef, attrs []model.KeyValue) {
		t.Helper()
		if _, _, err := eng.ObserveRelation(change.RelationObservation{
			Type: typ, From: from, To: to, Attributes: attrs, EventTime: parityT0,
		}); err != nil {
			t.Fatalf("observe relation %s: %v", typ, err)
		}
	}
	svc := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: "service.instance", Identity: []model.KeyValue{pkv("service.instance.id", id)}}
	}
	host := func(id string) change.EndpointRef {
		return change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{pkv("host.id", id)}}
	}
	ep := change.EndpointRef{Type: "network.endpoint", Identity: epIdentity}
	proc := change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{pkv("pid", "100")}}

	rel(model.RelRunsOn, proc, host("ha"), nil)
	rel(model.RelRunsOn, svc("svc-a"), host("ha"), nil)
	rel(model.RelRunsOn, svc("svc-b"), host("hb"), nil)
	rel("depends_on", svc("svc-a"), ep, nil)
	rel("depends_on", svc("svc-b"), ep, nil)
	rel(model.RelSameAs, host("ha-alias"), host("ha"), []model.KeyValue{
		{Key: "confidence", Value: model.DoubleValue(0.95)},
		{Key: "basis", Value: model.StringValue("hyperv-kvp")},
	})

	s := New(g, st)
	s.now = func() time.Time { return parityT0.Add(2 * time.Minute) }
	res := &resolvers.Resolver{Graph: g, Store: st, Engine: eng, Now: func() time.Time { return parityT0.Add(2 * time.Minute) }}
	c := client.New(graphql.NewHandler(res, graphql.Config{}))
	return s, c
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// runParity asks both surfaces the same question and fails on any divergence.
func runParity(t *testing.T, ctx context.Context, s *Server, c *client.Client, in FindPathInput) *struct {
	Reachable bool
	Hops      int
	Path      []struct {
		Entity      struct{ ID string }
		ViaRelation *string
		Direction   *string
	}
	Convergences     []struct{ ID string }
	ConvergenceTotal int
	ConvergenceNote  *string
} {
	t.Helper()
	_, mcpOut, err := s.findPath(ctx, nil, in)
	if err != nil {
		t.Fatalf("mcp find_path %+v: %v", in, err)
	}
	var rel *string
	if in.RelationType != "" {
		r := in.RelationType
		rel = &r
	}
	var resp parityResp
	if err := c.Post(parityQuery, &resp,
		client.Var("from", in.FromID), client.Var("to", in.ToID), client.Var("rel", rel)); err != nil {
		t.Fatalf("graphql path: %v", err)
	}
	if resp.Path == nil {
		t.Fatal("graphql path = null on a known graph")
	}
	gp := resp.Path

	if gp.Reachable != mcpOut.Reachable {
		t.Errorf("reachable: graphql %v, mcp %v", gp.Reachable, mcpOut.Reachable)
	}
	if gp.Hops != mcpOut.Hops {
		t.Errorf("hops: graphql %d, mcp %d", gp.Hops, mcpOut.Hops)
	}
	if len(gp.Path) != len(mcpOut.Path) {
		t.Fatalf("path length: graphql %d, mcp %d", len(gp.Path), len(mcpOut.Path))
	}
	for i := range gp.Path {
		if gp.Path[i].Entity.ID != mcpOut.Path[i].Entity.ID {
			t.Errorf("hop %d entity: graphql %s, mcp %s", i, gp.Path[i].Entity.ID, mcpOut.Path[i].Entity.ID)
		}
		if derefStr(gp.Path[i].ViaRelation) != mcpOut.Path[i].ViaRelation {
			t.Errorf("hop %d viaRelation: graphql %q, mcp %q", i, derefStr(gp.Path[i].ViaRelation), mcpOut.Path[i].ViaRelation)
		}
		if derefStr(gp.Path[i].Direction) != mcpOut.Path[i].Direction {
			t.Errorf("hop %d direction: graphql %q, mcp %q", i, derefStr(gp.Path[i].Direction), mcpOut.Path[i].Direction)
		}
	}
	if len(gp.Convergences) != len(mcpOut.Convergences) {
		t.Fatalf("convergences: graphql %d, mcp %d", len(gp.Convergences), len(mcpOut.Convergences))
	}
	for i := range gp.Convergences {
		if gp.Convergences[i].ID != mcpOut.Convergences[i].ID {
			t.Errorf("convergence %d: graphql %s, mcp %s", i, gp.Convergences[i].ID, mcpOut.Convergences[i].ID)
		}
	}
	if gp.ConvergenceTotal != mcpOut.ConvergenceTotal {
		t.Errorf("convergenceTotal: graphql %d, mcp %d", gp.ConvergenceTotal, mcpOut.ConvergenceTotal)
	}
	// The two surfaces word the note in their own vocabulary (max_depth and
	// get_neighbors on MCP, maxHops and relations on GraphQL), so parity here
	// is presence: both answer the finding, or neither does.
	if (derefStr(gp.ConvergenceNote) == "") != (mcpOut.ConvergenceNote == "") {
		t.Errorf("convergenceNote presence: graphql %q, mcp %q", derefStr(gp.ConvergenceNote), mcpOut.ConvergenceNote)
	}
	return gp
}

// TestPathParityMCPAndGraphQL pins that both surfaces answer find_path/path
// questions identically, because both stand on internal/pathfind.
func TestPathParityMCPAndGraphQL(t *testing.T) {
	s, c := parityStack(t)
	ctx := context.Background()

	t.Run("reachable", func(t *testing.T) {
		gp := runParity(t, ctx, s, c, FindPathInput{FromID: "process:pid=100", ToID: "host:host.id=ha"})
		if !gp.Reachable || gp.Hops != 1 {
			t.Fatalf("reachable=%v hops=%d, want true/1", gp.Reachable, gp.Hops)
		}
	})

	t.Run("reachable through strong same_as", func(t *testing.T) {
		gp := runParity(t, ctx, s, c, FindPathInput{FromID: "host:host.id=ha-alias", ToID: "process:pid=100"})
		if !gp.Reachable {
			t.Fatal("the strong alias must reach the process on both surfaces")
		}
	})

	t.Run("unreachable with convergence", func(t *testing.T) {
		gp := runParity(t, ctx, s, c, FindPathInput{FromID: "host:host.id=ha", ToID: "host:host.id=hb"})
		if gp.Reachable {
			t.Fatal("hosts meeting at a shared endpoint must not be reachable")
		}
		if gp.ConvergenceTotal != 1 || len(gp.Convergences) != 1 {
			t.Fatalf("convergences: total=%d listed=%d, want 1/1", gp.ConvergenceTotal, len(gp.Convergences))
		}
		if gp.ConvergenceNote == nil || !strings.Contains(*gp.ConvergenceNote, "not evidence") {
			t.Fatalf("convergenceNote = %v, want text containing \"not evidence\"", gp.ConvergenceNote)
		}
	})

	t.Run("relationType filter", func(t *testing.T) {
		gp := runParity(t, ctx, s, c, FindPathInput{FromID: "process:pid=100", ToID: "host:host.id=ha", RelationType: "depends_on"})
		if gp.Reachable {
			t.Fatal("the only edge is runs_on; a depends_on filter must make the path unreachable on both surfaces")
		}
	})
}
