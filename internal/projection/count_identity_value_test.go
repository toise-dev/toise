package projection

import (
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func TestCountByIdentityValue(t *testing.T) {
	graph := New()

	var debIDs []model.EntityID
	for i := 0; i < 3; i++ {
		id := model.NewEntityID()
		debIDs = append(debIDs, id)
		graph.Apply(model.Event{Entity: &model.EntityEvent{
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:       id,
				Type:     model.TypeHostSoftware,
				Identity: []model.KeyValue{kv("host.id", "h1"), kv("artifact.type", "deb"), kv("senhub.software.id", string(id))},
			},
		}})
	}
	for _, typ := range []string{"rpm", "snap", "pkgsrc"} {
		id := model.NewEntityID()
		graph.Apply(model.Event{Entity: &model.EntityEvent{
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:       id,
				Type:     model.TypeHostSoftware,
				Identity: []model.KeyValue{kv("host.id", "h1"), kv("artifact.type", typ), kv("senhub.software.id", string(id))},
			},
		}})
	}
	id := model.NewEntityID()
	graph.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:       id,
			Type:     model.TypeHostSoftware,
			Identity: []model.KeyValue{kv("host.id", "h1"), {Key: "artifact.type", Value: model.IntValue(7)}, kv("senhub.software.id", string(id))},
		},
	}})
	id = model.NewEntityID()
	graph.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:       id,
			Type:     model.TypeHostSoftware,
			Identity: []model.KeyValue{kv("host.id", "h1"), kv("senhub.software.id", string(id))},
		},
	}})
	hostID := model.NewEntityID()
	graph.Apply(entityCreated(hostID, model.TypeHost, kv("host.id", "h1")))

	graph.Apply(model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityDeleted,
		Entity: model.Entity{
			ID:       debIDs[0],
			Type:     model.TypeHostSoftware,
			Identity: []model.KeyValue{kv("host.id", "h1"), kv("artifact.type", "deb"), kv("senhub.software.id", string(debIDs[0]))},
		},
	}})

	got := graph.CountByIdentityValue(model.TypeHostSoftware, "artifact.type")
	want := map[string]int{"deb": 2, "rpm": 1, "snap": 1, "pkgsrc": 1, "": 2}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("CountByIdentityValue() = %v, want %v", got, want)
	}

	fresh := New()
	empty := fresh.CountByIdentityValue(model.TypeHostSoftware, "artifact.type")
	if empty == nil {
		t.Fatal("CountByIdentityValue() on fresh graph is nil, want non-nil empty map")
	}
	if len(empty) != 0 {
		t.Errorf("CountByIdentityValue() on fresh graph = %v, want empty", empty)
	}
}
