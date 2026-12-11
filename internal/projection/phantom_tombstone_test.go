package projection

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func phantomEntity(id string) model.Entity {
	return model.Entity{
		ID:       model.EntityID(id),
		Type:     "host",
		Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(id)}},
	}
}

func phantomEvent(ct model.ChangeType, e model.Entity, t time.Time) model.Event {
	return model.Event{
		Entity: &model.EntityEvent{
			ChangeType: ct,
			Entity:     e,
			EventTime:  t,
			RecordedAt: t,
		},
	}
}

func TestDeleteOfUnknownIDLeavesNothing(t *testing.T) {
	g := NewWithTombstoneCap(2)
	now := time.Now()

	ghost := phantomEntity("ghost")
	g.Apply(phantomEvent(model.EntityDeleted, ghost, now))

	if _, found, deleted := g.GetEntity("ghost"); found || deleted {
		t.Fatalf("GetEntity(ghost) = found=%v deleted=%v, want false,false", found, deleted)
	}

	for _, ev := range g.SnapshotEvents(now) {
		if ev.Entity == nil {
			continue
		}
		id := ev.Entity.Entity.ID
		if id == "" || id == "ghost" {
			t.Fatalf("SnapshotEvents contains unexpected entity event for id %q", id)
		}
	}
}

func TestPhantomDeletesDoNotEvictRealTombstones(t *testing.T) {
	g := NewWithTombstoneCap(2)
	now := time.Now()

	a := phantomEntity("a")
	g.Apply(phantomEvent(model.EntityCreated, a, now))
	g.Apply(phantomEvent(model.EntityDeleted, a, now))

	for i := 0; i < 5; i++ {
		p := phantomEntity("p" + string(rune('0'+i)))
		g.Apply(phantomEvent(model.EntityDeleted, p, now))
	}

	if _, found, deleted := g.GetEntity("a"); !found || !deleted {
		t.Fatalf("GetEntity(a) = found=%v deleted=%v, want true,true", found, deleted)
	}

	id, ok := g.MatchTombstone("host", a.Identity)
	if !ok || id != "a" {
		t.Fatalf("MatchTombstone(a) = %q,%v; want \"a\",true", id, ok)
	}
}
