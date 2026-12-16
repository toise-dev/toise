package pathfind

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

// fakeGraph is the smallest traverse.Graph the walker needs: entities with a
// deleted flag and a flat relation list. RelationsTouching returns every
// relation whose From or To is id and (relType=="" or Type==relType), sorted
// by relation ID so traversal order is deterministic.
type fakeGraph struct {
	entities  map[model.EntityID]model.Entity
	deleted   map[model.EntityID]bool
	relations []model.Relation
}

func (g *fakeGraph) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	e, ok := g.entities[id]
	return e, ok, g.deleted[id]
}

func (g *fakeGraph) ListEntities(typ string) []model.Entity {
	var out []model.Entity
	for _, e := range g.entities {
		if typ == "" || e.Type == typ {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (g *fakeGraph) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	var out []model.Relation
	for _, r := range g.relations {
		if typ != "" && r.Type != typ {
			continue
		}
		if from != "" && r.From != from {
			continue
		}
		if to != "" && r.To != to {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (g *fakeGraph) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	var out []model.Relation
	for _, r := range g.relations {
		if relType != "" && r.Type != relType {
			continue
		}
		if r.From == id || r.To == id {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func ent(id, typ string) model.Entity {
	return model.Entity{ID: model.EntityID(id), Type: typ}
}

// TestFindReachablePathWithDirections pins the per-hop edge bookkeeping: the
// start hop carries no via/direction, an edge walked forward is outgoing and
// an edge walked backward is incoming.
func TestFindReachablePathWithDirections(t *testing.T) {
	g := &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"a": ent("a", "service.instance"),
			"b": ent("b", "host"),
			"c": ent("c", "process"),
		},
		relations: []model.Relation{
			{ID: "r1", Type: "runs_on", From: "c", To: "b", Structural: true},
			{ID: "r2", Type: "depends_on", From: "a", To: "b", Structural: true},
		},
	}
	res := Find(g, "a", "c", "", MaxDepth, 0.9)
	if !res.Reachable {
		t.Fatal("a should reach c: outgoing to b, then incoming along c's runs_on")
	}
	if len(res.Hops) != 3 {
		t.Fatalf("hops entries = %d, want 3", len(res.Hops))
	}
	if res.Hops[0].Entity.ID != "a" || res.Hops[0].ViaRelation != "" || res.Hops[0].Direction != "" {
		t.Errorf("start hop = (%s, %q, %q), want (a, \"\", \"\")",
			res.Hops[0].Entity.ID, res.Hops[0].ViaRelation, res.Hops[0].Direction)
	}
	if res.Hops[1].ViaRelation != "depends_on" || res.Hops[1].Direction != "outgoing" {
		t.Errorf("hop 1 = (%q, %q), want (depends_on, outgoing)", res.Hops[1].ViaRelation, res.Hops[1].Direction)
	}
	if res.Hops[2].ViaRelation != "runs_on" || res.Hops[2].Direction != "incoming" {
		t.Errorf("hop 2 = (%q, %q), want (runs_on, incoming)", res.Hops[2].ViaRelation, res.Hops[2].Direction)
	}
}

// TestFindFromEqualsTo: the trivial path is a real answer — reachable, zero
// edges, one hop entry.
func TestFindFromEqualsTo(t *testing.T) {
	g := &fakeGraph{entities: map[model.EntityID]model.Entity{"a": ent("a", "host")}}
	res := Find(g, "a", "a", "", MaxDepth, 0.9)
	if !res.Reachable {
		t.Fatal("from == to must be reachable")
	}
	if len(res.Hops) != 1 || res.Hops[0].Entity.ID != "a" {
		t.Fatalf("hops = %+v, want exactly the start entity", res.Hops)
	}
	if res.Hops[0].ViaRelation != "" || res.Hops[0].Direction != "" {
		t.Errorf("start hop = (%q, %q), want no via/direction", res.Hops[0].ViaRelation, res.Hops[0].Direction)
	}
}

// TestFindUnreachable: two islands are a first-class "not reachable", not an
// error, and carry no convergences.
func TestFindUnreachable(t *testing.T) {
	g := &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"a": ent("a", "host"),
			"b": ent("b", "host"),
		},
		relations: []model.Relation{},
	}
	res := Find(g, "a", "b", "", MaxDepth, 0.9)
	if res.Reachable {
		t.Fatal("disconnected entities must not be reachable")
	}
	if res.Hops != nil {
		t.Errorf("hops = %+v, want nil when unreachable", res.Hops)
	}
	if res.HasConvergence || res.ConvergenceTotal != 0 || len(res.Convergences) != 0 {
		t.Errorf("convergences: has=%v total=%d listed=%d, want none",
			res.HasConvergence, res.ConvergenceTotal, len(res.Convergences))
	}
}

// TestFindDepthCap: a 3-edge path exists at depth 3 and is honestly reported
// unreachable at depth 2 — the cap is the caller's clamp, Find uses it as given.
func TestFindDepthCap(t *testing.T) {
	g := &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"n1": ent("n1", "host"), "n2": ent("n2", "host"), "n3": ent("n3", "host"), "n4": ent("n4", "host"),
		},
		relations: []model.Relation{
			{ID: "e1", Type: "connected_to", From: "n1", To: "n2"},
			{ID: "e2", Type: "connected_to", From: "n2", To: "n3"},
			{ID: "e3", Type: "connected_to", From: "n3", To: "n4"},
		},
	}
	if res := Find(g, "n1", "n4", "", 3, 0.9); !res.Reachable || len(res.Hops) != 4 {
		t.Fatalf("depth 3: reachable=%v hops=%d, want true/4", res.Reachable, len(res.Hops))
	}
	if res := Find(g, "n1", "n4", "", 2, 0.9); res.Reachable {
		t.Fatal("depth 2 must not reach a 3-edge path")
	}
}

// TestFindRelationTypeFilter: the filter applies to every edge of the walk, so
// a path that needs a filtered-out edge type is unreachable.
func TestFindRelationTypeFilter(t *testing.T) {
	g := &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"a": ent("a", "process"), "b": ent("b", "host"), "c": ent("c", "network.endpoint"),
		},
		relations: []model.Relation{
			{ID: "e1", Type: "runs_on", From: "a", To: "b"},
			{ID: "e2", Type: "depends_on", From: "b", To: "c"},
		},
	}
	if res := Find(g, "a", "c", "", MaxDepth, 0.9); !res.Reachable {
		t.Fatal("unfiltered walk should reach c")
	}
	if res := Find(g, "a", "c", "runs_on", MaxDepth, 0.9); res.Reachable {
		t.Fatal("path needs a depends_on edge; a runs_on filter must make it unreachable")
	}
}

// convergenceGraph mirrors the fleet shape from the MCP tests:
//
//	hostA <-runs_on- svcA -depends_on-> ep <-depends_on- svcB -runs_on-> hostB
func convergenceGraph() *fakeGraph {
	ep := model.Entity{ID: "01EP_STORE", Type: "network.endpoint", Identity: []model.KeyValue{
		{Key: "server.address", Value: model.StringValue("217.182.253.243")},
		{Key: "server.port", Value: model.IntValue(9000)},
		{Key: "network.transport", Value: model.StringValue("tcp")},
	}}
	return &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"01HOST_A":   ent("01HOST_A", "host"),
			"01HOST_B":   ent("01HOST_B", "host"),
			"01EP_STORE": ep,
			"01SVC_A":    ent("01SVC_A", "service.instance"),
			"01SVC_B":    ent("01SVC_B", "service.instance"),
		},
		relations: []model.Relation{
			{ID: "r1", Type: "runs_on", From: "01SVC_A", To: "01HOST_A", Structural: true},
			{ID: "r3", Type: "runs_on", From: "01SVC_B", To: "01HOST_B", Structural: true},
			{ID: "r4", Type: "depends_on", From: "01SVC_A", To: ep.ID, Structural: true},
			{ID: "r5", Type: "depends_on", From: "01SVC_B", To: ep.ID, Structural: true},
		},
	}
}

// TestFindRefusesToTransitATerminal pins #442: a shared endpoint is a
// convergence, never a route. The walk must report the endpoint instead of
// building a path through it.
func TestFindRefusesToTransitATerminal(t *testing.T) {
	res := Find(convergenceGraph(), "01SVC_A", "01SVC_B", "", MaxDepth, 0.9)
	if res.Reachable {
		t.Fatal("a shared terminal must not be transited")
	}
	if res.Hops != nil {
		t.Errorf("hops = %+v, want nil: no path may be built through a convergence", res.Hops)
	}
	if !res.HasConvergence {
		t.Fatal("the shared endpoint must be reported as a convergence")
	}
	if res.ConvergenceTotal != 1 {
		t.Fatalf("convergence total = %d, want 1", res.ConvergenceTotal)
	}
	if len(res.Convergences) != 1 || res.Convergences[0].ID != "01EP_STORE" {
		t.Fatalf("convergences = %+v, want exactly the endpoint", res.Convergences)
	}
}

// TestFindConvergencesCapped: the list is capped at MaxConvergences but the
// total stays honest, and the list is sorted ascending by IdentityHash.
func TestFindConvergencesCapped(t *testing.T) {
	g := &fakeGraph{entities: map[model.EntityID]model.Entity{
		"svcA": ent("svcA", "service.instance"),
		"svcB": ent("svcB", "service.instance"),
	}}
	for i := 0; i < 12; i++ {
		id := model.EntityID(fmt.Sprintf("01EP_%02d", i))
		g.entities[id] = model.Entity{ID: id, Type: "network.endpoint", Identity: []model.KeyValue{
			{Key: "server.address", Value: model.StringValue(fmt.Sprintf("10.0.0.%d", i+1))},
			{Key: "server.port", Value: model.IntValue(9000)},
			{Key: "network.transport", Value: model.StringValue("tcp")},
		}}
		g.relations = append(g.relations,
			model.Relation{ID: model.RelationID(fmt.Sprintf("ra%d", i)), Type: "depends_on", From: "svcA", To: id, Structural: true},
			model.Relation{ID: model.RelationID(fmt.Sprintf("rb%d", i)), Type: "depends_on", From: "svcB", To: id, Structural: true})
	}
	res := Find(g, "svcA", "svcB", "", MaxDepth, 0.9)
	if res.Reachable {
		t.Fatal("services meeting at shared endpoints are not connected")
	}
	if res.ConvergenceTotal != 12 {
		t.Fatalf("convergence total = %d, want the true count 12", res.ConvergenceTotal)
	}
	if len(res.Convergences) != MaxConvergences {
		t.Fatalf("listed convergences = %d, want the cap %d", len(res.Convergences), MaxConvergences)
	}
	prev := ""
	for i, e := range res.Convergences {
		h := e.IdentityHash()
		if i > 0 && h < prev {
			t.Fatalf("convergences not sorted by IdentityHash: %q before %q", prev, h)
		}
		prev = h
	}
}

// TestConvergenceEntitiesAnyAddressSurvivesTheCap pins that convergenceEntities
// caps the listed entities at MaxConvergences while still reporting the full
// total, and that anyAddress reflects the whole result set even when the
// address entity itself was cut from the listed slice (entities of type
// "host" sort before model.TypeNetworkAddress).
func TestConvergenceEntitiesAnyAddressSurvivesTheCap(t *testing.T) {
	hosts := make([]model.Entity, 0, 10)
	ids := make([]model.EntityID, 0, 11)
	for i := 0; i < MaxConvergences; i++ {
		e := ent(fmt.Sprintf("host-%02d", i), "host")
		hosts = append(hosts, e)
		ids = append(ids, e.ID)
	}
	addr := ent("addr-1", model.TypeNetworkAddress)

	t.Run("address beyond the cap still sets anyAddress", func(t *testing.T) {
		g := &fakeGraph{entities: map[model.EntityID]model.Entity{}}
		for _, e := range hosts {
			g.entities[e.ID] = e
		}
		g.entities[addr.ID] = addr

		listed, total, anyAddress := convergenceEntities(g, append(ids, addr.ID))

		if len(listed) != MaxConvergences {
			t.Fatalf("listed %d entities, want %d", len(listed), MaxConvergences)
		}
		if total != 11 {
			t.Fatalf("total = %d, want 11", total)
		}
		for _, e := range listed {
			if e.ID == addr.ID {
				t.Fatalf("address %s listed despite the cap", addr.ID)
			}
		}
		if !anyAddress {
			t.Fatal("anyAddress = false, want true for a set containing an address")
		}
	})

	t.Run("no address means anyAddress is false", func(t *testing.T) {
		g := &fakeGraph{entities: map[model.EntityID]model.Entity{}}
		for _, e := range hosts {
			g.entities[e.ID] = e
		}

		_, total, anyAddress := convergenceEntities(g, ids)

		if total != 10 {
			t.Fatalf("total = %d, want 10", total)
		}
		if anyAddress {
			t.Fatal("anyAddress = true, want false without an address entity")
		}
	})
}

func sameAsRel(id string, from, to model.EntityID, conf float64) model.Relation {
	return model.Relation{ID: model.RelationID(id), Type: model.RelSameAs, From: from, To: to,
		Attributes: []model.KeyValue{
			{Key: "confidence", Value: model.DoubleValue(conf)},
			{Key: "basis", Value: model.StringValue("hyperv-kvp")},
		}}
}

// TestFindSameAsThreshold: a weak alias is not crossed at threshold 0.9; a
// strong one is, and shows up as a same_as hop.
func TestFindSameAsThreshold(t *testing.T) {
	g := &fakeGraph{
		entities: map[model.EntityID]model.Entity{
			"vmA":   ent("vmA", model.TypeComputeVM),
			"vmW":   ent("vmW", model.TypeComputeVM),
			"hostB": ent("hostB", model.TypeHost),
			"procX": ent("procX", model.TypeProcess),
		},
		relations: []model.Relation{
			{ID: "r1", Type: model.RelRunsOn, From: "procX", To: "hostB", Structural: true},
			sameAsRel("s1", "vmA", "hostB", 0.95), // strong alias -> traversable
			sameAsRel("s2", "vmW", "hostB", 0.5),  // weak alias -> not traversable
		},
	}

	strong := Find(g, "vmA", "procX", "", MaxDepth, 0.9)
	if !strong.Reachable {
		t.Fatal("vmA should reach procX through the strong same_as alias")
	}
	sawSameAs := false
	for _, h := range strong.Hops {
		if h.ViaRelation == model.RelSameAs {
			sawSameAs = true
		}
	}
	if !sawSameAs {
		t.Errorf("hops = %+v, want a same_as hop on the path", strong.Hops)
	}

	weak := Find(g, "vmW", "procX", "", MaxDepth, 0.9)
	if weak.Reachable {
		t.Fatal("0.5 confidence is below the 0.9 threshold; the alias must not be crossed")
	}
}

// TestConvergenceNoteText pins the wording: the convergence is a finding, not
// proof, and the note agrees in number with the convergence count.
func TestConvergenceNoteText(t *testing.T) {
	one := ConvergenceNote(1, false, MCPHopCap, MCPFollowUp)
	for _, want := range []string{"not evidence", "entity", "this destination"} {
		if !strings.Contains(one, want) {
			t.Errorf("note(1) = %q, want it to contain %q", one, want)
		}
	}
	if strings.Contains(one, "these destinations") {
		t.Errorf("note(1) = %q, must use the singular destination wording", one)
	}

	two := ConvergenceNote(2, false, MCPHopCap, MCPFollowUp)
	for _, want := range []string{"not evidence", "entities", "these destinations"} {
		if !strings.Contains(two, want) {
			t.Errorf("note(2) = %q, want it to contain %q", two, want)
		}
	}
	if strings.Contains(two, "this destination") {
		t.Errorf("note(2) = %q, must use the plural destination wording", two)
	}
}

// TestConvergenceNoteMCPWording pins the exact MCP note byte for byte: the
// hop-cap and follow-up vocabulary became parameters, and MCP's words must
// keep producing the text that shipped before that change.
func TestConvergenceNoteMCPWording(t *testing.T) {
	want := "no path within max_depth, but both ends depend on 1 shared terminal entity. " +
		"They were reached from both sides and NOT crossed: dialing this destination is not evidence that the two ends " +
		"communicate with each other, and treating it as a hop is how a convergence gets reported as a route. " +
		"Call get_neighbors on one to see who else dials it."
	if got := ConvergenceNote(1, false, MCPHopCap, MCPFollowUp); got != want {
		t.Errorf("MCP note =\n%q\nwant\n%q", got, want)
	}
}

// TestConvergenceNoteSurfaceVocabulary: a caller passing its own words gets
// them, and neither of MCP's leaks into another surface's note.
func TestConvergenceNoteSurfaceVocabulary(t *testing.T) {
	note := ConvergenceNote(2, false, "maxHops", "Query the relations targeting one of them to see who else dials it.")
	for _, want := range []string{"maxHops", "Query the relations targeting one of them"} {
		if !strings.Contains(note, want) {
			t.Errorf("note = %q, want it to contain %q", note, want)
		}
	}
	for _, banned := range []string{"max_depth", "get_neighbors"} {
		if strings.Contains(note, banned) {
			t.Errorf("note = %q, must not contain MCP's %q", note, banned)
		}
	}
}
