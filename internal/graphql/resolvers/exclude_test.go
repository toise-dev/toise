package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func excludeGraph(t *testing.T) *projection.Graph {
	t.Helper()
	g := projection.New()
	for i, typ := range []string{"host", "process", "host", "process", "host"} {
		id := string(rune('a' + i))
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
	g.Apply(model.Event{Entity: &model.EntityEvent{
		EventID:    "c-z",
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:       "z",
			Type:     "container",
			Identity: []model.KeyValue{{Key: "id", Value: model.StringValue("z")}},
		},
	}})
	g.Apply(model.Event{Relation: &model.RelationEvent{
		EventID:    "r1",
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID: model.ComputeRelationID("runs_on", "a", "c"), Type: "runs_on",
			From: "a", To: "c",
		},
	}})
	g.Apply(model.Event{Relation: &model.RelationEvent{
		EventID:    "r2",
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID: model.ComputeRelationID("runs_on", "a", "z"), Type: "runs_on",
			From: "a", To: "z",
		},
	}})
	g.Apply(model.Event{Relation: &model.RelationEvent{
		EventID:    "r3",
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID: model.ComputeRelationID("talks_to", "a", "ghost"), Type: "talks_to",
			From: "a", To: "ghost",
		},
	}})
	// Excluded by its source end.
	g.Apply(model.Event{Relation: &model.RelationEvent{
		EventID:    "r4",
		ChangeType: model.RelationAdded,
		Relation: model.Relation{
			ID: model.ComputeRelationID("runs_on", "z", "b"), Type: "runs_on",
			From: "z", To: "b",
		},
	}})
	return g
}

func TestEntitiesExcludeTypesPaging(t *testing.T) {
	r := newReplicaResolver(excludeGraph(t), &fakeEventReader{journal: hexJournal(0x55)}, time.Now())
	first := 2
	var after *string
	var sizes []int
	for {
		conn, err := r.Entities(context.Background(),
			&generated.EntityFilter{ExcludeTypes: []string{"container"}}, &first, after, nil)
		if err != nil {
			t.Fatal(err)
		}
		if conn.TotalCount != 5 {
			t.Fatalf("totalCount = %d, want 5", conn.TotalCount)
		}
		sizes = append(sizes, len(conn.Edges))
		for _, e := range conn.Edges {
			if e.Node.Type == "container" {
				t.Fatalf("excluded entity returned: %+v", e.Node)
			}
		}
		if !conn.PageInfo.HasNextPage {
			break
		}
		after = conn.PageInfo.EndCursor
	}
	if len(sizes) != 3 || sizes[0] != 2 || sizes[1] != 2 || sizes[2] != 1 {
		t.Fatalf("page sizes = %v, want [2 2 1]", sizes)
	}
}

func TestEntitiesExcludeTypesMatchPath(t *testing.T) {
	r := newReplicaResolver(excludeGraph(t), &fakeEventReader{journal: hexJournal(0x55)}, time.Now())
	conn, err := r.Entities(context.Background(),
		&generated.EntityFilter{
			Match:        []generated.AttributeMatch{{Key: "id", Value: "z"}},
			ExcludeTypes: []string{"container"},
		}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if conn.TotalCount != 0 || len(conn.Edges) != 0 {
		t.Fatalf("totalCount = %d, edges = %d, want 0, 0", conn.TotalCount, len(conn.Edges))
	}
}

func TestEntitiesNoExclusionUnchanged(t *testing.T) {
	r := newReplicaResolver(excludeGraph(t), &fakeEventReader{journal: hexJournal(0x55)}, time.Now())
	for name, filter := range map[string]*generated.EntityFilter{
		"nil filter":    nil,
		"empty exclude": {},
	} {
		conn, err := r.Entities(context.Background(), filter, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if conn.TotalCount != 6 {
			t.Errorf("%s: totalCount = %d, want 6", name, conn.TotalCount)
		}
	}
}

func TestRelationsExcludeEndpointTypes(t *testing.T) {
	r := newReplicaResolver(excludeGraph(t), &fakeEventReader{journal: hexJournal(0x55)}, time.Now())
	conn, err := r.Relations(context.Background(),
		&generated.RelationFilter{ExcludeEndpointTypes: []string{"container"}}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if conn.TotalCount != 2 || len(conn.Edges) != 2 {
		t.Fatalf("totalCount = %d, edges = %d, want 2, 2", conn.TotalCount, len(conn.Edges))
	}
	for _, e := range conn.Edges {
		if e.Node.ToID == "z" || e.Node.FromID == "z" {
			t.Fatalf("relation to excluded endpoint returned")
		}
	}
}
