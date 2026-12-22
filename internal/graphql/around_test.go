package graphql_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

const arDiffQuery = `query($from: String!, $to: String, $entityType: String, $relationType: String, $limit: Int, $around: String, $depth: Int) {
	graphDiff(from: $from, to: $to, entityType: $entityType, relationType: $relationType, limit: $limit, around: $around, depth: $depth) {
		around {
			entity {
				id
				identityFingerprint
				type
			}
			depth
			neighborhoodSize
		}
		totals {
			entitiesChanged
			relationsAdded
		}
		entitiesChanged {
			entity {
				id
			}
		}
		truncated
	}
}`

type arEntityRef struct {
	ID                  string `json:"id"`
	IdentityFingerprint string `json:"identityFingerprint"`
	Type                string `json:"type"`
}

type arAround struct {
	Entity           arEntityRef `json:"entity"`
	Depth            int         `json:"depth"`
	NeighborhoodSize int         `json:"neighborhoodSize"`
}

type arTotals struct {
	EntitiesChanged int `json:"entitiesChanged"`
	RelationsAdded  int `json:"relationsAdded"`
}

type arChangedEntity struct {
	Entity struct {
		ID string `json:"id"`
	} `json:"entity"`
}

type arGraphDiff struct {
	Around          *arAround         `json:"around"`
	Totals          arTotals          `json:"totals"`
	EntitiesChanged []arChangedEntity `json:"entitiesChanged"`
	Truncated       bool              `json:"truncated"`
}

type arDiffResponse struct {
	GraphDiff arGraphDiff `json:"graphDiff"`
}

// arFixture extends the base stack with the chain
//
//	h1 <- proc 100 <- proc 200 <- proc 300
//
// plus an unrelated host h2. Every entity in the chain (including proc 100)
// receives attribute updates inside the window starting at t0+20s so that it
// shows up in entitiesChanged.
type arFixture struct {
	*stack
	proc200 model.EntityID
	proc300 model.EntityID
	host2   model.EntityID
}

func arStack(t *testing.T) *arFixture {
	t.Helper()
	f := &arFixture{stack: newStack(t)}
	eng := f.engine

	ev200, err200 := eng.ObserveEntity(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "200")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0,
	})
	if err200 != nil {
		t.Fatalf("observing process 200: %v", err200)
	}
	f.proc200 = ev200.Entity.Entity.ID

	ev300, err300 := eng.ObserveEntity(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "300")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0,
	})
	if err300 != nil {
		t.Fatalf("observing process 300: %v", err300)
	}
	f.proc300 = ev300.Entity.Entity.ID

	evH2, errH2 := eng.ObserveEntity(change.EntityObservation{
		Type:       model.TypeHost,
		Identity:   []model.KeyValue{kv("host.id", "h2")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0,
	})
	if errH2 != nil {
		t.Fatalf("observing host h2: %v", errH2)
	}
	f.host2 = evH2.Entity.Entity.ID

	if _, _, errRel200 := eng.ObserveRelation(change.RelationObservation{
		Type:      model.RelRunsOn,
		From:      change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "200")}},
		To:        change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "100")}},
		EventTime: t0,
	}); errRel200 != nil {
		t.Fatalf("observing relation proc 200 -> proc 100: %v", errRel200)
	}

	if _, _, errRel300 := eng.ObserveRelation(change.RelationObservation{
		Type:      model.RelRunsOn,
		From:      change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "300")}},
		To:        change.EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "200")}},
		EventTime: t0,
	}); errRel300 != nil {
		t.Fatalf("observing relation proc 300 -> proc 200: %v", errRel300)
	}

	upd := func(obs change.EntityObservation, label string) {
		t.Helper()
		if _, errUpd := eng.ObserveEntity(obs); errUpd != nil {
			t.Fatalf("updating %s: %v", label, errUpd)
		}
	}

	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "100")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0.Add(35 * time.Second),
	}, "process 100 status up")
	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "100")},
		Attributes: []model.KeyValue{kv("status", "down")},
		EventTime:  t0.Add(65 * time.Second),
	}, "process 100 status down")

	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "200")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0.Add(30 * time.Second),
	}, "process 200 status up")
	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "200")},
		Attributes: []model.KeyValue{kv("status", "down")},
		EventTime:  t0.Add(60 * time.Second),
	}, "process 200 status down")

	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "300")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0.Add(40 * time.Second),
	}, "process 300 status up")
	upd(change.EntityObservation{
		Type:       model.TypeProcess,
		Identity:   []model.KeyValue{kv("pid", "300")},
		Attributes: []model.KeyValue{kv("status", "down")},
		EventTime:  t0.Add(70 * time.Second),
	}, "process 300 status down")

	upd(change.EntityObservation{
		Type:       model.TypeHost,
		Identity:   []model.KeyValue{kv("host.id", "h2")},
		Attributes: []model.KeyValue{kv("status", "up")},
		EventTime:  t0.Add(30 * time.Second),
	}, "host h2 status up")
	upd(change.EntityObservation{
		Type:       model.TypeHost,
		Identity:   []model.KeyValue{kv("host.id", "h2")},
		Attributes: []model.KeyValue{kv("status", "down")},
		EventTime:  t0.Add(90 * time.Second),
	}, "host h2 status down")

	return f
}

func arID(id model.EntityID) string {
	return fmt.Sprint(id)
}

// arVars builds the base variables for a graphDiff call: the window starts at
// t0+20s so every fixture update falls inside it. Extra options are appended.
func arVars(extra ...client.Option) []client.Option {
	return append([]client.Option{
		client.Var("from", t0.Add(20*time.Second).Format(time.RFC3339)),
	}, extra...)
}

func arMustDiff(t *testing.T, c *client.Client, opts ...client.Option) arGraphDiff {
	t.Helper()
	var resp arDiffResponse
	c.MustPost(arDiffQuery, &resp, arVars(opts...)...)
	return resp.GraphDiff
}

func arPostDiff(t *testing.T, c *client.Client, opts ...client.Option) (arGraphDiff, error) {
	t.Helper()
	var resp arDiffResponse
	err := c.Post(arDiffQuery, &resp, arVars(opts...)...)
	return resp.GraphDiff, err
}

func arSorted(g arGraphDiff) []string {
	ids := make([]string, 0, len(g.EntitiesChanged))
	for _, e := range g.EntitiesChanged {
		ids = append(ids, e.Entity.ID)
	}
	slices.Sort(ids)
	return ids
}

func arWantIDs(ids ...string) []string {
	want := append([]string(nil), ids...)
	slices.Sort(want)
	return want
}

func arCheckIDs(t *testing.T, label string, g arGraphDiff, want ...string) {
	t.Helper()
	sortedWant := arWantIDs(want...)
	got := arSorted(g)
	if !slices.Equal(got, sortedWant) {
		t.Fatalf("%s: entitiesChanged ids = %v, want %v", label, got, sortedWant)
	}
}

func arCheckAbsent(t *testing.T, label, id string, g arGraphDiff) {
	t.Helper()
	if slices.Contains(arSorted(g), id) {
		t.Fatalf("%s: entitiesChanged must not include %s, got %v", label, id, arSorted(g))
	}
}

func arWantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected a GraphQL error containing %q, got nil", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("expected a GraphQL error containing %q, got %q", want, err.Error())
	}
}

func TestGraphDiffAroundDepth(t *testing.T) {
	f := arStack(t)
	c := f.client(t)
	hostID := arID(f.hostID)
	procID := arID(f.procID)
	proc200 := arID(f.proc200)
	proc300 := arID(f.proc300)
	host2 := arID(f.host2)

	g1 := arMustDiff(t, c, client.Var("around", hostID), client.Var("depth", 1))
	if g1.Around == nil {
		t.Fatalf("expected the around echo when around is provided")
	}
	fp := g1.Around.Entity.IdentityFingerprint
	if fp == "" {
		t.Fatalf("expected the around echo to expose the host identity fingerprint")
	}
	arCheckIDs(t, "depth 1", g1, hostID, procID)

	g2 := arMustDiff(t, c, client.Var("around", fp), client.Var("depth", 2))
	arCheckIDs(t, "depth 2", g2, hostID, procID, proc200)

	gDefault := arMustDiff(t, c, client.Var("around", hostID))
	arCheckIDs(t, "default depth", gDefault, hostID, procID, proc200)
	if !slices.Equal(arSorted(gDefault), arSorted(g2)) {
		t.Fatalf("default depth must match depth 2: got %v, want %v", arSorted(gDefault), arSorted(g2))
	}

	g3 := arMustDiff(t, c, client.Var("around", fp), client.Var("depth", 3))
	arCheckIDs(t, "depth 3", g3, hostID, procID, proc200, proc300)

	for _, tc := range []struct {
		label string
		g     arGraphDiff
	}{
		{"depth 1", g1},
		{"depth 2", g2},
		{"default depth", gDefault},
		{"depth 3", g3},
	} {
		arCheckAbsent(t, tc.label, host2, tc.g)
	}
}

func TestGraphDiffAroundHandleForms(t *testing.T) {
	f := arStack(t)
	c := f.client(t)
	hostID := arID(f.hostID)
	procID := arID(f.procID)

	gByID := arMustDiff(t, c, client.Var("around", hostID), client.Var("depth", 1))
	if gByID.Around == nil {
		t.Fatalf("expected the around echo when around is given as an id")
	}
	fp := gByID.Around.Entity.IdentityFingerprint
	if fp == "" {
		t.Fatalf("expected the around echo to expose the host identity fingerprint")
	}

	gByFingerprint := arMustDiff(t, c, client.Var("around", fp), client.Var("depth", 1))
	gByInline := arMustDiff(t, c, client.Var("around", "host:host.id=h1"), client.Var("depth", 1))

	want := arWantIDs(hostID, procID)
	for _, tc := range []struct {
		label string
		g     arGraphDiff
	}{
		{"around as id", gByID},
		{"around as fingerprint", gByFingerprint},
		{"around as inline identity", gByInline},
	} {
		if got := arSorted(tc.g); !slices.Equal(got, want) {
			t.Fatalf("%s: entitiesChanged ids = %v, want %v", tc.label, got, want)
		}
	}
}

func TestGraphDiffAroundTotalsOnlyNeighborhood(t *testing.T) {
	f := arStack(t)
	c := f.client(t)
	hostID := arID(f.hostID)
	host2 := arID(f.host2)

	without := arMustDiff(t, c)
	if got := without.Totals.EntitiesChanged; got != 5 {
		t.Fatalf("totals.entitiesChanged without around = %d, want 5 (h1, proc 100, proc 200, proc 300, h2)", got)
	}
	if !slices.Contains(arSorted(without), host2) {
		t.Fatalf("entitiesChanged without around must include h2, got %v", arSorted(without))
	}

	with := arMustDiff(t, c, client.Var("around", hostID), client.Var("depth", 1))
	if got := with.Totals.EntitiesChanged; got != 2 {
		t.Fatalf("totals.entitiesChanged with around = %d, want 2 (h1 and proc 100 only)", got)
	}
	arCheckAbsent(t, "with around", host2, with)
}

func TestGraphDiffAroundEcho(t *testing.T) {
	f := arStack(t)
	c := f.client(t)
	hostID := arID(f.hostID)

	g := arMustDiff(t, c, client.Var("around", hostID))
	if g.Around == nil {
		t.Fatalf("expected the around echo when around is provided")
	}
	if g.Around.Depth != 2 {
		t.Fatalf("around.depth = %d, want default 2", g.Around.Depth)
	}
	if g.Around.NeighborhoodSize <= 0 {
		t.Fatalf("around.neighborhoodSize = %d, want a positive value", g.Around.NeighborhoodSize)
	}
	if g.Around.Entity.ID != hostID {
		t.Fatalf("around.entity.id = %q, want %q", g.Around.Entity.ID, hostID)
	}

	gNoAround := arMustDiff(t, c)
	if gNoAround.Around != nil {
		t.Fatalf("expected around to be absent without around, got %+v", *gNoAround.Around)
	}
}

func TestGraphDiffAroundErrors(t *testing.T) {
	c := arStack(t).client(t)

	_, errUnknown := arPostDiff(t, c, client.Var("around", "host:host.id=missing"))
	arWantErr(t, errUnknown, "not in the live graph")

	_, errNoAround := arPostDiff(t, c, client.Var("depth", 2))
	arWantErr(t, errNoAround, "needs around")

	_, errZero := arPostDiff(t, c, client.Var("around", "host:host.id=h1"), client.Var("depth", 0))
	arWantErr(t, errZero, "depth 0 is outside 1..4")

	_, errBig := arPostDiff(t, c, client.Var("around", "host:host.id=h1"), client.Var("depth", 5))
	arWantErr(t, errBig, "outside 1..4")
}
