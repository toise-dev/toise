package projection

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func TestTypeChangeLeavesOldTypeIndex(t *testing.T) {
	now := time.Now()
	g := New()

	mk := func(id, typ string) model.Entity {
		return model.Entity{
			ID:       model.EntityID(id),
			Type:     typ,
			Identity: []model.KeyValue{{Key: "k", Value: model.StringValue(id)}},
		}
	}

	g.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated, Entity: mk("x", "a"), EventTime: now, RecordedAt: now,
	}})
	g.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityAttributeUpdated, Entity: mk("x", "b"), EventTime: now, RecordedAt: now,
	}})
	g.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated, Entity: mk("y", "b"), EventTime: now, RecordedAt: now,
	}})

	if got := g.EntitiesOfType("a"); len(got) != 0 {
		t.Fatalf("EntitiesOfType(a) = %d entities, want 0", len(got))
	}
	if got := g.EntitiesOfType("b"); len(got) != 2 {
		t.Fatalf("EntitiesOfType(b) = %d entities, want 2", len(got))
	}

	page, _, total := g.PageEntitiesExcept("a", nil, "", 10)
	if total != 0 || len(page) != 0 {
		t.Fatalf("PageEntitiesExcept(a, nil) = total %d, page %d, want 0, 0", total, len(page))
	}

	page, _, total = g.PageEntitiesExcept("b", nil, "", 10)
	if total != 2 || len(page) != 2 {
		t.Fatalf("PageEntitiesExcept(b, nil) = total %d, page %d, want 2, 2", total, len(page))
	}
	for _, e := range page {
		if e.Type != "b" {
			t.Fatalf("page entity %s has type %q, want \"b\"", e.ID, e.Type)
		}
	}

	_, _, total = g.PageEntitiesExcept("", map[string]struct{}{"a": {}}, "", 10)
	if total != 2 {
		t.Fatalf("PageEntitiesExcept(\"\", exclude a) total = %d, want 2", total)
	}

	page, _, total = g.PageEntitiesExcept("", map[string]struct{}{"b": {}}, "", 10)
	if total != 0 || len(page) != 0 {
		t.Fatalf("PageEntitiesExcept(\"\", exclude b) = total %d, page %d, want 0, 0", total, len(page))
	}
}
