package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// arDepth returns a pointer to v for GraphDiffInput.Depth.
func arDepth(v int) *int { return &v }

// arEntity builds a live "host" entity with a host.name identity key.
func arEntity(name string) model.Entity {
	return model.Entity{
		ID:         model.EntityID("id-" + name),
		Type:       "host",
		Identity:   []model.KeyValue{cvKV("host.name", name)},
		Attributes: []model.KeyValue{cvKV("status", "ok")},
	}
}

// arRelationRemovedEvent builds a relation_removed event for the time index.
func arRelationRemovedEvent(eventID string, from, to model.EntityID, at time.Time) model.Event {
	rel := model.Relation{
		ID:   model.RelationID("rel-" + eventID),
		Type: "connected_to",
		From: from,
		To:   to,
	}
	return model.Event{
		Relation: &model.RelationEvent{
			EventID:       eventID,
			ChangeType:    model.RelationRemoved,
			Relation:      rel,
			EventTime:     at,
			RecordedAt:    at,
			SchemaVersion: "v1",
		},
	}
}

// arServer wires a fake store (byTime in chronological order, byEntity
// derived from the events) and a fixed clock into a new Server.
func arServer(t *testing.T, events []model.Event, g *fakeGraph) *Server {
	t.Helper()
	st := &fakeStore{byTime: events, horizon: cvT0.Add(2 * time.Hour)}
	st.byEntity = make(map[model.EntityID][]model.Event)
	for _, ev := range events {
		if ev.Entity != nil {
			key := ev.Entity.Entity.ID
			st.byEntity[key] = append(st.byEntity[key], ev)
		}
	}
	s := New(g, st)
	s.now = func() time.Time { return cvT0.Add(time.Hour) }
	return s
}

// arFixture holds a server, its live graph and the named entities.
type arFixture struct {
	s    *Server
	g    *fakeGraph
	ents map[string]model.Entity
}

// arSetup builds the standard fixture: live hosts X, A, B, C, U (relations
// X-A, B-A, B-C), a deleted-in-window neighbor Z (not in the live graph,
// with a relation_removed X-Z event), creation events before the window and
// update events inside the window. extraEntities are additional unrelated
// live entities with creation before and update inside the window.
func arSetup(t *testing.T, extraEntities []model.Entity) *arFixture {
	t.Helper()

	baseNames := []string{"x", "a", "b", "c", "u", "z"}
	ents := make(map[string]model.Entity)
	for _, n := range baseNames {
		ents[n] = arEntity(n)
	}

	var events []model.Event
	for _, n := range baseNames {
		events = append(events, cvEvent("create-"+n, model.EntityCreated, ents[n], cvT0, nil))
	}
	for _, e := range extraEntities {
		events = append(events, cvEvent("create-"+string(e.ID), model.EntityCreated, e, cvT0, nil))
	}
	minute := 10
	for _, n := range []string{"x", "a", "b", "c", "u"} {
		minute++
		events = append(events, cvEvent("upd-"+n, model.EntityAttributeUpdated, ents[n],
			cvT0.Add(time.Duration(minute)*time.Minute), []string{"status"}))
	}
	events = append(events, cvEvent("del-z", model.EntityDeleted, ents["z"],
		cvT0.Add(20*time.Minute), nil))
	events = append(events, arRelationRemovedEvent("xz-removed",
		ents["x"].ID, ents["z"].ID, cvT0.Add(20*time.Minute)))
	for _, e := range extraEntities {
		events = append(events, cvEvent("upd-"+string(e.ID), model.EntityAttributeUpdated, e,
			cvT0.Add(30*time.Minute), []string{"status"}))
	}

	g := &fakeGraph{
		entities: make(map[model.EntityID]model.Entity),
		deleted:  make(map[model.EntityID]bool),
		relations: []model.Relation{
			{ID: "rel-x-a", Type: "connected_to", From: ents["x"].ID, To: ents["a"].ID},
			{ID: "rel-b-a", Type: "connected_to", From: ents["b"].ID, To: ents["a"].ID},
			{ID: "rel-b-c", Type: "connected_to", From: ents["b"].ID, To: ents["c"].ID},
		},
	}
	for _, n := range []string{"x", "a", "b", "c", "u"} {
		g.entities[ents[n].ID] = ents[n]
	}
	for _, e := range extraEntities {
		g.entities[e.ID] = e
	}

	return &arFixture{s: arServer(t, events, g), g: g, ents: ents}
}

// arWindow returns the RFC3339 bounds of the diff window (cvT0+5m .. cvT0+50m).
func arWindow() (string, string) {
	return cvT0.Add(5 * time.Minute).Format(time.RFC3339),
		cvT0.Add(50 * time.Minute).Format(time.RFC3339)
}

// arChangedIDs returns the sorted ids of out.EntitiesChanged.
func arChangedIDs(out GraphDiffOutput) []string {
	ids := make([]string, 0, len(out.EntitiesChanged))
	for _, ed := range out.EntitiesChanged {
		ids = append(ids, ed.ID)
	}
	sort.Strings(ids)
	return ids
}

func TestGraphDiffAroundDepth(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	cases := []struct {
		depth int
		want  []string
	}{
		{1, []string{"id-a", "id-x"}},
		{2, []string{"id-a", "id-b", "id-x"}},
		{4, []string{"id-a", "id-b", "id-c", "id-x"}},
	}
	for _, tc := range cases {
		out, err := arDiff(f.s, ctx, GraphDiffInput{
			From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(tc.depth), Limit: 100,
		})
		if err != nil {
			t.Fatalf("depth %d: graphDiff returned error: %v", tc.depth, err)
		}
		got := arChangedIDs(out)
		if len(got) != len(tc.want) {
			t.Fatalf("depth %d: changed ids = %v, want %v", tc.depth, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("depth %d: changed ids = %v, want %v", tc.depth, got, tc.want)
			}
		}
		for _, id := range got {
			if id == string(f.ents["u"].ID) {
				t.Fatalf("depth %d: unrelated entity %q must never appear, got %v", tc.depth, id, got)
			}
		}
	}

	outDefault, errDefault := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: nil, Limit: 100,
	})
	if errDefault != nil {
		t.Fatalf("default depth: graphDiff returned error: %v", errDefault)
	}
	outTwo, errTwo := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(2), Limit: 100,
	})
	if errTwo != nil {
		t.Fatalf("depth 2: graphDiff returned error: %v", errTwo)
	}
	gotDefault := arChangedIDs(outDefault)
	gotTwo := arChangedIDs(outTwo)
	if len(gotDefault) != len(gotTwo) {
		t.Fatalf("default depth ids = %v, want same as depth 2: %v", gotDefault, gotTwo)
	}
	for i := range gotDefault {
		if gotDefault[i] != gotTwo[i] {
			t.Fatalf("default depth ids = %v, want same as depth 2: %v", gotDefault, gotTwo)
		}
	}
}

func TestGraphDiffAroundTotalsOnlyNeighborhood(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	outAround, errAround := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(1), Limit: 100,
	})
	if errAround != nil {
		t.Fatalf("around call returned error: %v", errAround)
	}
	if outAround.Totals.EntitiesChanged != 2 {
		t.Fatalf("around totals.EntitiesChanged = %d, want 2 (X and A only)", outAround.Totals.EntitiesChanged)
	}

	outPlain, errPlain := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Limit: 100,
	})
	if errPlain != nil {
		t.Fatalf("call without Around returned error: %v", errPlain)
	}
	if outPlain.Totals.EntitiesChanged != 5 {
		t.Fatalf("totals.EntitiesChanged without Around = %d, want 5 (X, A, B, C, U)", outPlain.Totals.EntitiesChanged)
	}
	if outAround.Totals.EntitiesChanged >= outPlain.Totals.EntitiesChanged {
		t.Fatalf("around totals (%d) must be smaller than totals without Around (%d)",
			outAround.Totals.EntitiesChanged, outPlain.Totals.EntitiesChanged)
	}
}

func TestGraphDiffAroundWindowExtension(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	out, err := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(1), Limit: 100,
	})
	if err != nil {
		t.Fatalf("graphDiff returned error: %v", err)
	}

	relFound := false
	for _, r := range out.RelationsRemoved {
		if r.FromID == string(f.ents["x"].ID) && r.ToID == string(f.ents["z"].ID) ||
			r.FromID == string(f.ents["z"].ID) && r.ToID == string(f.ents["x"].ID) {
			relFound = true
		}
	}
	if !relFound {
		t.Fatalf("RelationsRemoved does not include the removed X-Z relation, got %v", out.RelationsRemoved)
	}

	delFound := false
	for _, d := range out.EntitiesDeleted {
		if d.ID == string(f.ents["z"].ID) {
			delFound = true
		}
	}
	if !delFound {
		t.Fatalf("EntitiesDeleted does not include Z, got %+v", out.EntitiesDeleted)
	}
}

func TestGraphDiffAroundEcho(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	out, err := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Limit: 100,
	})
	if err != nil {
		t.Fatalf("graphDiff returned error: %v", err)
	}
	if out.Around == nil {
		t.Fatalf("out.Around is nil, want neighborhood echo")
	}
	if out.Around.Entity.ID != string(f.ents["x"].ID) {
		t.Fatalf("out.Around.Entity.ID = %q, want %q", out.Around.Entity.ID, string(f.ents["x"].ID))
	}
	if out.Around.Depth != 2 {
		t.Fatalf("out.Around.Depth = %d, want 2 (defaulted)", out.Around.Depth)
	}
	if out.Around.NeighborhoodSize != 4 {
		t.Fatalf("out.Around.NeighborhoodSize = %d, want 4 (X, A, B plus Z via window)", out.Around.NeighborhoodSize)
	}

	outPlain, errPlain := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Limit: 100,
	})
	if errPlain != nil {
		t.Fatalf("graphDiff without Around returned error: %v", errPlain)
	}
	if outPlain.Around != nil {
		t.Fatalf("out.Around = %+v, want nil without Around", outPlain.Around)
	}
}

func TestGraphDiffAroundFormsOfHandle(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	x := f.ents["x"]
	handles := []struct {
		name string
		h    string
	}{
		{"entity id", string(x.ID)},
		{"identity fingerprint", x.IdentityHash()},
		{"inline identity", "host:host.name=x"},
	}

	want := []string{"id-a", "id-x"}
	for _, tc := range handles {
		out, err := arDiff(f.s, ctx, GraphDiffInput{
			From: from, To: to, Around: tc.h, Depth: arDepth(1), Limit: 100,
		})
		if err != nil {
			t.Fatalf("%s: graphDiff returned error: %v", tc.name, err)
		}
		got := arChangedIDs(out)
		if len(got) != len(want) {
			t.Fatalf("%s: changed ids = %v, want %v", tc.name, got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("%s: changed ids = %v, want %v", tc.name, got, want)
			}
		}
		if out.Around == nil || out.Around.Entity.ID != string(x.ID) {
			t.Fatalf("%s: around echo does not resolve to entity %q", tc.name, x.ID)
		}
	}
}

func TestGraphDiffAroundErrors(t *testing.T) {
	f := arSetup(t, nil)
	from, to := arWindow()
	ctx := context.Background()

	if _, errUnknown := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: "host:host.name=nobody",
	}); errUnknown == nil {
		t.Fatalf("unknown handle: expected error, got nil")
	}

	_, errNotLive := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["z"].ID),
	})
	if errNotLive == nil {
		t.Fatalf("entity not in live graph: expected error, got nil")
	}
	if !strings.Contains(errNotLive.Error(), "not in the live graph") {
		t.Fatalf("entity not in live graph: error = %q, want it to contain %q", errNotLive, "not in the live graph")
	}

	f.g.deleted[model.EntityID(string(f.ents["a"].ID))] = true
	if _, errDeleted := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["a"].ID),
	}); errDeleted == nil {
		t.Fatalf("deleted-in-live-graph entity: expected error, got nil")
	}

	_, errZero := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(0),
	})
	if errZero == nil {
		t.Fatalf("explicit depth 0: expected error, got nil")
	}
	if !strings.Contains(errZero.Error(), "depth 0 is outside 1..4") {
		t.Fatalf("explicit depth 0: error = %q, want it to contain %q", errZero, "depth 0 is outside 1..4")
	}

	badInputs := []struct {
		name string
		in   GraphDiffInput
	}{
		{"depth without Around", GraphDiffInput{From: from, To: to, Depth: arDepth(2)}},
		{"depth too large", GraphDiffInput{From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(5)}},
		{"depth negative", GraphDiffInput{From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(-1)}},
	}
	for _, tc := range badInputs {
		if _, errBad := arDiff(f.s, ctx, tc.in); errBad == nil {
			t.Fatalf("%s: expected error, got nil", tc.name)
		}
	}
}

func TestGraphDiffAroundLimitNotCrowded(t *testing.T) {
	extras := make([]model.Entity, 0, 30)
	for i := 0; i < 30; i++ {
		extras = append(extras, arEntity(fmt.Sprintf("n%02d", i)))
	}
	f := arSetup(t, extras)
	from, to := arWindow()
	ctx := context.Background()

	out, err := arDiff(f.s, ctx, GraphDiffInput{
		From: from, To: to, Around: string(f.ents["x"].ID), Depth: arDepth(2), Limit: 5,
	})
	if err != nil {
		t.Fatalf("graphDiff returned error: %v", err)
	}
	if out.Totals.EntitiesChanged != 3 {
		t.Fatalf("totals.EntitiesChanged = %d, want 3 (only X, A, B in the neighborhood)", out.Totals.EntitiesChanged)
	}
	got := arChangedIDs(out)
	want := []string{"id-a", "id-b", "id-x"}
	if len(got) != len(want) {
		t.Fatalf("changed ids = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("changed ids = %v, want %v", got, want)
		}
	}
	if len(out.EntitiesChanged) != 3 {
		t.Fatalf("len(EntitiesChanged) = %d, want 3 listed items", len(out.EntitiesChanged))
	}
	if out.Truncated {
		t.Fatalf("Truncated = true, want false: unrelated entities must not crowd the limit")
	}
}

func arDiff(s *Server, ctx context.Context, in GraphDiffInput) (GraphDiffOutput, error) {
	_, out, err := s.graphDiff(ctx, nil, in)
	return out, err
}
