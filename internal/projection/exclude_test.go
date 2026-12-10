package projection

import (
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func excludeAddEntity(g *Graph, id, typ string) {
	g.Apply(model.Event{Entity: &model.EntityEvent{
		EventID:    "c-" + id,
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:       model.EntityID(id),
			Type:     typ,
			Identity: []model.KeyValue{{Key: "id", Value: model.StringValue(id)}},
		},
	}})
}

func excludeAddRelation(g *Graph, relType, from, to string) {
	g.Apply(model.Event{Relation: &model.RelationEvent{
		EventID:    "r-" + relType + "-" + from + "-" + to,
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID:   model.ComputeRelationID(relType, model.EntityID(from), model.EntityID(to)),
			Type: relType, From: model.EntityID(from), To: model.EntityID(to),
		},
	}})
}

func TestPageEntitiesExceptFullPagesAndTotal(t *testing.T) {
	g := New()
	for i, typ := range []string{"host", "process", "host", "process", "host"} {
		excludeAddEntity(g, string(rune('a'+i)), typ)
	}
	excludeAddEntity(g, "z", "container")

	exclude := map[string]struct{}{"container": {}}

	var after string
	var sizes []int
	var total int
	for {
		page, next, n := g.PageEntitiesExcept("", exclude, after, 2)
		total = n
		sizes = append(sizes, len(page))
		for _, e := range page {
			if e.Type == "container" {
				t.Fatalf("excluded entity %q returned", e.ID)
			}
		}
		if next == "" {
			break
		}
		after = page[len(page)-1].IdentityHash()
	}
	if total != 5 {
		t.Fatalf("total = %d, want 5", total)
	}
	if len(sizes) != 3 || sizes[0] != 2 || sizes[1] != 2 || sizes[2] != 1 {
		t.Fatalf("page sizes = %v, want [2 2 1]", sizes)
	}
}

func TestPageEntitiesExceptNilAndEmptyNoop(t *testing.T) {
	g := New()
	excludeAddEntity(g, "a", "host")
	excludeAddEntity(g, "b", "container")

	for name, exclude := range map[string]map[string]struct{}{
		"nil":   nil,
		"empty": {},
	} {
		_, _, total := g.PageEntitiesExcept("", exclude, "", 10)
		if total != 2 {
			t.Errorf("%s: total = %d, want 2", name, total)
		}
	}
}

func TestPageRelationsExceptEndpointTypes(t *testing.T) {
	g := New()
	excludeAddEntity(g, "p1", "process")
	excludeAddEntity(g, "h1", "host")
	excludeAddEntity(g, "c1", "container")
	// "ghost" is unknown to the graph.
	excludeAddRelation(g, "runs_on", "p1", "h1")
	excludeAddRelation(g, "runs_on", "p1", "c1")
	excludeAddRelation(g, "talks_to", "p1", "ghost")
	excludeAddRelation(g, "runs_on", "c1", "h1") // excluded by its source end

	exclude := map[string]struct{}{"container": {}}
	page, _, total := g.PageRelationsExcept("", "", "", exclude, "", 10)
	if total != 2 || len(page) != 2 {
		t.Fatalf("total = %d, len(page) = %d, want 2, 2", total, len(page))
	}
	for _, r := range page {
		if r.To == model.EntityID("c1") || r.From == model.EntityID("c1") {
			t.Fatalf("relation to excluded endpoint returned: %s", r.ID)
		}
	}
	if _, _, totalNoop := g.PageRelationsExcept("", "", "", nil, "", 10); totalNoop != 4 {
		t.Fatalf("nil exclusion total = %d, want 4", totalNoop)
	}
}
