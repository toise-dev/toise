package netdiff

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

var _ AroundGraph = (*arGraph)(nil)

type arGraph struct {
	entities  map[model.EntityID]model.Entity
	deleted   map[model.EntityID]struct{}
	relations []model.Relation
	handles   map[string]model.EntityID
}

func arNewGraph() *arGraph {
	return &arGraph{
		entities: make(map[model.EntityID]model.Entity),
		deleted:  make(map[model.EntityID]struct{}),
		handles:  make(map[string]model.EntityID),
	}
}

func (g *arGraph) arAdd(id model.EntityID, typ string) {
	g.entities[id] = model.Entity{ID: id, Type: typ}
}

func (g *arGraph) arAddDeleted(id model.EntityID, typ string) {
	g.entities[id] = model.Entity{ID: id, Type: typ}
	g.deleted[id] = struct{}{}
}

func (g *arGraph) arAddRelation(id model.RelationID, relType string, from, to model.EntityID) {
	g.relations = append(g.relations, model.Relation{ID: id, Type: relType, From: from, To: to})
}

func (g *arGraph) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	ent, ok := g.entities[id]
	if !ok {
		return model.Entity{}, false, false
	}
	if _, isDeleted := g.deleted[id]; isDeleted {
		return ent, true, true
	}
	return ent, true, false
}

func (g *arGraph) ListEntities(typ string) []model.Entity {
	var out []model.Entity
	for _, ent := range g.entities {
		if _, isDeleted := g.deleted[ent.ID]; isDeleted {
			continue
		}
		if typ != "" && ent.Type != typ {
			continue
		}
		out = append(out, ent)
	}
	return out
}

func (g *arGraph) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	var out []model.Relation
	for _, rel := range g.relations {
		if typ != "" && rel.Type != typ {
			continue
		}
		if from != "" && rel.From != from {
			continue
		}
		if to != "" && rel.To != to {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func (g *arGraph) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	var out []model.Relation
	for _, rel := range g.relations {
		if rel.From != id && rel.To != id {
			continue
		}
		if relType != "" && rel.Type != relType {
			continue
		}
		out = append(out, rel)
	}
	return out
}

func (g *arGraph) ResolveHandle(handle string) (model.EntityID, bool) {
	id, ok := g.handles[handle]
	return id, ok
}

func arSet(ids ...model.EntityID) map[model.EntityID]struct{} {
	set := make(map[model.EntityID]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func arAssertSet(t *testing.T, got map[model.EntityID]struct{}, want ...model.EntityID) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("set has %d elements, want %d", len(got), len(want))
	}
	for _, id := range want {
		if _, ok := got[id]; !ok {
			t.Fatalf("set is missing entity %q", id)
		}
	}
}

func arIntPtr(v int) *int {
	return &v
}

func arDepthString(depth *int) string {
	if depth == nil {
		return "nil"
	}
	return strconv.Itoa(*depth)
}

func arEntry(seq uint64, ev model.Event) Entry {
	return Entry{Seq: seq, Event: ev}
}

func arEntityUpdate(seq uint64, id model.EntityID) Entry {
	return arEntry(seq, model.Event{Entity: &model.EntityEvent{
		ChangeType:  model.EntityAttributeUpdated,
		Entity:      model.Entity{ID: id, Type: "service"},
		ChangedKeys: []string{"name"},
	}})
}

func arRelationAdded(seq uint64, id model.RelationID, from, to model.EntityID) Entry {
	return arEntry(seq, model.Event{Relation: &model.RelationEvent{
		ChangeType: model.RelationAdded,
		Relation:   model.Relation{ID: id, Type: "link", From: from, To: to},
	}})
}

func arRelationRemoved(seq uint64, id model.RelationID, from, to model.EntityID) Entry {
	return arEntry(seq, model.Event{Relation: &model.RelationEvent{
		ChangeType: model.RelationRemoved,
		Relation:   model.Relation{ID: id, Type: "link", From: from, To: to},
	}})
}

func TestAroundDepth(t *testing.T) {
	cases := []struct {
		name      string
		around    string
		depth     *int
		want      int
		wantErr   bool
		errSubstr string
	}{
		{name: "no around and no depth", around: "", depth: nil, want: 0},
		{name: "depth without around", around: "", depth: arIntPtr(2), wantErr: true, errSubstr: "needs around"},
		{name: "explicit zero depth without around", around: "", depth: arIntPtr(0), wantErr: true, errSubstr: "needs around"},
		{name: "around defaults the depth", around: "svc", depth: nil, want: AroundDefaultDepth},
		{name: "explicit zero depth with around", around: "svc", depth: arIntPtr(0), wantErr: true, errSubstr: "depth 0 is outside 1..4"},
		{name: "depth above maximum", around: "svc", depth: arIntPtr(AroundMaxDepth + 1), wantErr: true},
		{name: "negative depth", around: "svc", depth: arIntPtr(-1), wantErr: true},
		{name: "depth at maximum", around: "svc", depth: arIntPtr(AroundMaxDepth), want: AroundMaxDepth},
	}
	for _, tc := range cases {
		got, arErr := AroundDepth(tc.around, tc.depth)
		if tc.wantErr {
			if arErr == nil {
				t.Fatalf("%s: AroundDepth(%q, %s): expected an error, got nil", tc.name, tc.around, arDepthString(tc.depth))
			}
			if tc.errSubstr != "" && !strings.Contains(arErr.Error(), tc.errSubstr) {
				t.Fatalf("%s: AroundDepth(%q, %s): expected error containing %q, got %q", tc.name, tc.around, arDepthString(tc.depth), tc.errSubstr, arErr.Error())
			}
			continue
		}
		if arErr != nil {
			t.Fatalf("%s: AroundDepth(%q, %s): unexpected error: %v", tc.name, tc.around, arDepthString(tc.depth), arErr)
		}
		if got != tc.want {
			t.Fatalf("%s: AroundDepth(%q, %s): got depth %d, want %d", tc.name, tc.around, arDepthString(tc.depth), got, tc.want)
		}
	}
}

func TestResolveAround(t *testing.T) {
	g := arNewGraph()
	g.arAdd("x", "service")
	g.arAddDeleted("dead", "service")
	g.handles["svc-x"] = "x"
	g.handles["svc-dead"] = "dead"

	ent, errLive := ResolveAround(g, "svc-x")
	if errLive != nil {
		t.Fatalf("ResolveAround(svc-x): unexpected error: %v", errLive)
	}
	if ent.ID != "x" {
		t.Fatalf("ResolveAround(svc-x): got entity %q, want %q", ent.ID, "x")
	}
	if ent.Type != "service" {
		t.Fatalf("ResolveAround(svc-x): got type %q, want %q", ent.Type, "service")
	}

	_, errUnknown := ResolveAround(g, "no-such-handle")
	if errUnknown == nil {
		t.Fatalf("ResolveAround(no-such-handle): expected an error, got nil")
	}
	if !strings.Contains(errUnknown.Error(), "not in the live graph") {
		t.Fatalf("ResolveAround(no-such-handle): expected error containing %q, got %q", "not in the live graph", errUnknown.Error())
	}
	if !strings.Contains(errUnknown.Error(), "entity_history") {
		t.Fatalf("ResolveAround(no-such-handle): expected error containing %q, got %q", "entity_history", errUnknown.Error())
	}

	_, errDeleted := ResolveAround(g, "svc-dead")
	if errDeleted == nil {
		t.Fatalf("ResolveAround(svc-dead): expected an error for a deleted entity, got nil")
	}
	if !strings.Contains(errDeleted.Error(), "not in the live graph") {
		t.Fatalf("ResolveAround(svc-dead): expected error containing %q, got %q", "not in the live graph", errDeleted.Error())
	}
	if !strings.Contains(errDeleted.Error(), "entity_history") {
		t.Fatalf("ResolveAround(svc-dead): expected error containing %q, got %q", "entity_history", errDeleted.Error())
	}
}

func TestNeighborhood(t *testing.T) {
	g := arNewGraph()
	for _, id := range []model.EntityID{"x", "a", "b", "c", "d"} {
		g.arAdd(id, "service")
	}
	g.arAddDeleted("dead", "service")
	g.arAddRelation("rel-xa", "link", "x", "a")
	g.arAddRelation("rel-ab", "link", "b", "a")
	g.arAddRelation("rel-bc", "link", "b", "c")
	g.arAddRelation("rel-cd", "link", "d", "c")
	g.arAddRelation("rel-bdead", "link", "b", "dead")

	setOne, errDepthOne := Neighborhood(g, "x", 1)
	if errDepthOne != nil {
		t.Fatalf("Neighborhood depth 1: unexpected error: %v", errDepthOne)
	}
	arAssertSet(t, setOne, "x", "a")

	setTwo, errDepthTwo := Neighborhood(g, "x", 2)
	if errDepthTwo != nil {
		t.Fatalf("Neighborhood depth 2: unexpected error: %v", errDepthTwo)
	}
	arAssertSet(t, setTwo, "x", "a", "b")

	setFour, errDepthFour := Neighborhood(g, "x", 4)
	if errDepthFour != nil {
		t.Fatalf("Neighborhood depth 4: unexpected error: %v", errDepthFour)
	}
	arAssertSet(t, setFour, "x", "a", "b", "c", "d")
	if _, hasDead := setFour["dead"]; hasDead {
		t.Fatalf("Neighborhood depth 4: deleted entity %q must not be traversed", "dead")
	}
}

func TestNeighborhoodCap(t *testing.T) {
	g := arNewGraph()
	g.arAdd("center", "service")
	for i := 0; i < AroundMaxEntities+1; i++ {
		leafID := model.EntityID(fmt.Sprintf("leaf-%d", i))
		g.arAdd(leafID, "service")
		g.arAddRelation(model.RelationID(fmt.Sprintf("rel-%d", i)), "link", "center", leafID)
	}

	_, errCap := Neighborhood(g, "center", 1)
	if errCap == nil {
		t.Fatalf("Neighborhood on a star of %d leaves: expected an error, got nil", AroundMaxEntities+1)
	}
	if !strings.Contains(errCap.Error(), "smaller depth") {
		t.Fatalf("Neighborhood on a star of %d leaves: expected error containing %q, got %q", AroundMaxEntities+1, "smaller depth", errCap.Error())
	}
}

func TestExtendByWindow(t *testing.T) {
	input := arSet("x")
	entries := []Entry{
		arRelationRemoved(1, "rel-xz", "x", "z"),
		arRelationAdded(2, "rel-zq", "z", "q"),
	}

	got, errExtend := ExtendByWindow(input, entries)
	if errExtend != nil {
		t.Fatalf("ExtendByWindow: unexpected error: %v", errExtend)
	}
	arAssertSet(t, got, "x", "z")
	if _, hasQ := got["q"]; hasQ {
		t.Fatalf("ExtendByWindow: entity %q must not be added, additions must not grow the set further", "q")
	}
	if len(input) != 1 {
		t.Fatalf("ExtendByWindow: input set was mutated, it now has %d elements, want 1", len(input))
	}
	if _, stillX := input["x"]; !stillX {
		t.Fatalf("ExtendByWindow: input set was mutated, entity %q is gone", "x")
	}
}

func TestExtendByWindowCap(t *testing.T) {
	input := arSet("x")
	entries := make([]Entry, 0, AroundMaxEntities+1)
	for i := 0; i < AroundMaxEntities+1; i++ {
		relID := model.RelationID(fmt.Sprintf("rel-xz-%d", i))
		neighborID := model.EntityID(fmt.Sprintf("z-%d", i))
		entries = append(entries, arRelationAdded(uint64(i+1), relID, "x", neighborID))
	}

	_, errCap := ExtendByWindow(input, entries)
	if errCap == nil {
		t.Fatalf("ExtendByWindow with %d relation additions: expected an error, got nil", AroundMaxEntities+1)
	}
	if !strings.Contains(errCap.Error(), "shorter window") {
		t.Fatalf("ExtendByWindow with %d relation additions: expected error containing %q, got %q", AroundMaxEntities+1, "shorter window", errCap.Error())
	}
}

func TestFoldEntitiesFilter(t *testing.T) {
	entries := []Entry{
		arEntityUpdate(1, "x"),
		arEntityUpdate(2, "a"),
		arEntityUpdate(3, "f"),
		arRelationAdded(4, "rel-fg", "f", "g"),
		arRelationAdded(5, "rel-xf", "x", "f"),
	}

	resRestricted := Fold(entries, Filter{Entities: arSet("x", "a")}, 100)
	if resRestricted.Totals.EntitiesChanged != 2 {
		t.Fatalf("Fold with entity filter: got EntitiesChanged %d, want 2", resRestricted.Totals.EntitiesChanged)
	}
	if resRestricted.Totals.RelationsAdded != 1 {
		t.Fatalf("Fold with entity filter: got RelationsAdded %d, want 1", resRestricted.Totals.RelationsAdded)
	}

	resAll := Fold(entries, Filter{}, 100)
	if resAll.Totals.EntitiesChanged != 3 {
		t.Fatalf("Fold without entity filter: got EntitiesChanged %d, want 3", resAll.Totals.EntitiesChanged)
	}
	if resAll.Totals.RelationsAdded != 2 {
		t.Fatalf("Fold without entity filter: got RelationsAdded %d, want 2", resAll.Totals.RelationsAdded)
	}

	resNone := Fold(entries, Filter{Entities: map[model.EntityID]struct{}{}}, 100)
	if resNone.Totals.EntitiesChanged != 0 {
		t.Fatalf("Fold with empty entity set: got EntitiesChanged %d, want 0", resNone.Totals.EntitiesChanged)
	}
	if resNone.Totals.RelationsAdded != 0 {
		t.Fatalf("Fold with empty entity set: got RelationsAdded %d, want 0", resNone.Totals.RelationsAdded)
	}
}

func TestFoldEntitiesFilterWithLimit(t *testing.T) {
	ids := []model.EntityID{"x", "a", "b", "c", "d"}
	entries := make([]Entry, 0, len(ids)+1)
	for i, id := range ids {
		entries = append(entries, arEntityUpdate(uint64(i+1), id))
	}
	entries = append(entries, arEntityUpdate(uint64(len(ids)+1), "f"))

	res := Fold(entries, Filter{Entities: arSet(ids...)}, 3)
	if !res.Truncated {
		t.Fatalf("Fold with limit 3 over %d entries: expected Truncated to be true", len(entries))
	}
	if res.Totals.EntitiesChanged != len(ids) {
		t.Fatalf("Fold with limit 3: got EntitiesChanged %d, want %d, totals must cover the whole restricted set", res.Totals.EntitiesChanged, len(ids))
	}
}
