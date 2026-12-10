package resolvers

import (
	"context"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func TestGroupSummaryResolver(t *testing.T) {
	g := projection.New()
	for _, e := range []model.Entity{
		{ID: "h1", Type: model.TypeHost, Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue("h1")}},
			Attributes: []model.KeyValue{{Key: "senhub.location.site", Value: model.StringValue("paris")}}},
		{ID: "p1", Type: model.TypeProcess, Identity: []model.KeyValue{{Key: "process.pid", Value: model.StringValue("1")}}},
	} {
		g.Apply(model.Event{Entity: &model.EntityEvent{EventID: "c-" + string(e.ID), ChangeType: model.EntityCreated, Entity: e}})
	}
	g.Apply(model.Event{Relation: &model.RelationEvent{EventID: "r", ChangeType: model.RelationAdded,
		Relation: model.Relation{ID: model.ComputeRelationID(model.RelRunsOn, "p1", "h1"), Type: model.RelRunsOn, From: "p1", To: "h1"}}})
	r := newReplicaResolver(g, &fakeEventReader{journal: hexJournal(0x66)}, time.Now())
	ctx := context.Background()

	if _, err := r.GroupSummary(ctx, "", nil, nil, nil, nil); err == nil {
		t.Fatal("an empty key must be refused")
	}

	s, err := r.GroupSummary(ctx, "senhub.location.site", nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalEntities != 2 || s.TotalRelations != 1 || len(s.Groups) != 1 || s.Groups[0].Value != "paris" || s.Groups[0].Direct != 1 || s.Groups[0].InternalRelations != 1 {
		t.Fatalf("inherit must default to true: %+v", s)
	}

	no := false
	s, err = r.GroupSummary(ctx, "senhub.location.site", &no, nil, []string{model.TypeHost}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalEntities != 1 || s.TotalRelations != 0 || len(s.Groups) != 1 || s.Groups[0].Value != "" || s.Links == nil {
		t.Fatalf("inherit=false with the host excluded: want one process without a value: %+v", s)
	}
}
