package groups

import (
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

type listOnly struct {
	entities      []model.Entity
	relations     []model.Relation
	entityCalls   int
	relationCalls int
}

func (l *listOnly) ListEntities(typ string) []model.Entity {
	l.entityCalls++
	return l.entities
}

func (l *listOnly) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	l.relationCalls++
	return l.relations
}

type counting struct {
	listOnly
	served bool
}

func (c *counting) GroupSummaryCounted(opt Options) (Summary, bool) {
	return Summary{Key: "sentinel", TotalEntities: 42}, c.served
}

func testEntities() []model.Entity {
	return []model.Entity{
		{ID: model.EntityID("h1"), Type: "host", Attributes: []model.KeyValue{{Key: "service.namespace", Value: model.StringValue("a")}}},
		{ID: model.EntityID("s1"), Type: "service.instance", Attributes: []model.KeyValue{{Key: "service.namespace", Value: model.StringValue("a")}}},
	}
}

func testRelations() []model.Relation {
	return []model.Relation{model.NewRelation("runs_on", "s1", "h1")}
}

func TestSummarizeFromUsesCounters(t *testing.T) {
	src := &counting{listOnly: listOnly{entities: testEntities(), relations: testRelations()}, served: true}
	opt := Options{Key: "service.namespace"}

	got := SummarizeFrom(src, opt)

	want := Summary{Key: "sentinel", TotalEntities: 42}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeFrom() = %+v, want %+v", got, want)
	}
	if src.entityCalls != 0 {
		t.Errorf("ListEntities called %d times, want 0", src.entityCalls)
	}
	if src.relationCalls != 0 {
		t.Errorf("ListRelations called %d times, want 0", src.relationCalls)
	}
}

func TestSummarizeFromFallsBack(t *testing.T) {
	entities := testEntities()
	relations := testRelations()
	src := &counting{listOnly: listOnly{entities: entities, relations: relations}, served: false}
	opt := Options{Key: "service.namespace"}

	got := SummarizeFrom(src, opt)

	want := Summarize(entities, relations, opt)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeFrom() = %+v, want %+v", got, want)
	}
	if src.entityCalls != 1 {
		t.Errorf("ListEntities called %d times, want 1", src.entityCalls)
	}
	if src.relationCalls != 1 {
		t.Errorf("ListRelations called %d times, want 1", src.relationCalls)
	}
}

func TestSummarizeFromPlainSource(t *testing.T) {
	entities := testEntities()
	relations := testRelations()
	src := &listOnly{entities: entities, relations: relations}
	opt := Options{Key: "service.namespace"}

	got := SummarizeFrom(src, opt)

	want := Summarize(entities, relations, opt)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeFrom() = %+v, want %+v", got, want)
	}
}
