package projection

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

type sequentialView struct {
	v *ScanView
}

func (s sequentialView) RangeEntities(fn func(model.Entity) bool) {
	s.v.RangeEntities(fn)
}

func (s sequentialView) RangeRelations(fn func(model.Relation) bool) {
	s.v.RangeRelations(fn)
}

func (s sequentialView) Entity(id model.EntityID) (model.Entity, bool) {
	return s.v.Entity(id)
}

func (s sequentialView) UniqueEntityIDs() bool { return true }

func TestPartitionedSummaryMatchesSequential(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 7))
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	g := New()

	sites := []string{"a", "b", "c", "d"}
	const numHosts = 400
	const numOthers = 20000

	for i := 0; i < numHosts; i++ {
		e := model.Entity{
			ID:       model.EntityID(fmt.Sprintf("h%d", i)),
			Type:     "host",
			Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(fmt.Sprintf("h%d", i))}},
		}
		if i%9 != 0 {
			e.Attributes = []model.KeyValue{{
				Key:   "senhub.location.site",
				Value: model.StringValue(sites[rnd.IntN(len(sites))]),
			}}
		}
		g.Apply(model.Event{Entity: &model.EntityEvent{
			ChangeType: model.EntityCreated,
			Entity:     e,
			EventTime:  now,
			RecordedAt: now,
		}})
	}

	types := []string{"process", "container", "host.service"}
	for i := 0; i < numOthers; i++ {
		e := model.Entity{
			ID:       model.EntityID(fmt.Sprintf("o%d", i)),
			Type:     types[rnd.IntN(len(types))],
			Identity: []model.KeyValue{{Key: "x.id", Value: model.StringValue(fmt.Sprintf("o%d", i))}},
		}
		if i%10 == 0 {
			e.Attributes = []model.KeyValue{{
				Key:   "senhub.location.site",
				Value: model.StringValue("e"),
			}}
		}
		g.Apply(model.Event{Entity: &model.EntityEvent{
			ChangeType: model.EntityCreated,
			Entity:     e,
			EventTime:  now,
			RecordedAt: now,
		}})
	}

	applyRel := func(n int, relType string, from, to model.EntityID) {
		g.Apply(model.Event{Relation: &model.RelationEvent{
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:   model.RelationID(fmt.Sprintf("r%d", n)),
				Type: relType,
				From: from,
				To:   to,
			},
			EventTime:  now,
			RecordedAt: now,
		}})
	}

	n := 0
	for i := 0; i < numOthers; i++ {
		applyRel(n, "runs_on",
			model.EntityID(fmt.Sprintf("o%d", i)),
			model.EntityID(fmt.Sprintf("h%d", rnd.IntN(numHosts))))
		n++
	}
	for i := 0; i < 3000; i++ {
		applyRel(n, "depends_on",
			model.EntityID(fmt.Sprintf("o%d", rnd.IntN(numOthers))),
			model.EntityID(fmt.Sprintf("o%d", rnd.IntN(numOthers))))
		n++
	}
	for i := 0; i < 2000; i++ {
		applyRel(n, "runs_on",
			model.EntityID(fmt.Sprintf("o%d", rnd.IntN(numOthers))),
			model.EntityID(fmt.Sprintf("o%d", rnd.IntN(numOthers))))
		n++
	}

	// Twin hosts share one identity (so one fingerprint) under two ids and
	// two sites. A child placed on both settles by edge order alone, so the
	// parallel walk must keep the sequential edge order across parts.
	for j := 0; j < 60; j++ {
		for twin, site := range []string{"a", "b"} {
			g.Apply(model.Event{Entity: &model.EntityEvent{
				ChangeType: model.EntityCreated,
				Entity: model.Entity{
					ID:         model.EntityID(fmt.Sprintf("t%d-%d", j, twin)),
					Type:       "host",
					Identity:   []model.KeyValue{{Key: "host.id", Value: model.StringValue(fmt.Sprintf("twin%d", j))}},
					Attributes: []model.KeyValue{{Key: "senhub.location.site", Value: model.StringValue(site)}},
				},
				EventTime:  now,
				RecordedAt: now,
			}})
		}
	}
	for i := 0; i < 600; i++ {
		child := model.EntityID(fmt.Sprintf("tc%d", i))
		g.Apply(model.Event{Entity: &model.EntityEvent{
			ChangeType: model.EntityCreated,
			Entity: model.Entity{ID: child, Type: "container",
				Identity: []model.KeyValue{{Key: "container.id", Value: model.StringValue(fmt.Sprintf("tc%d", i))}}},
			EventTime:  now,
			RecordedAt: now,
		}})
		j := rnd.IntN(60)
		applyRel(n, "runs_on", child, model.EntityID(fmt.Sprintf("t%d-0", j)))
		n++
		applyRel(n, "runs_on", child, model.EntityID(fmt.Sprintf("t%d-1", j)))
		n++
	}

	v := g.ScanSnapshot()
	if v.EntityParts() < 2 {
		t.Fatalf("graph too small to be split: %d parts", v.EntityParts())
	}

	opts := []groups.Options{
		{Key: "senhub.location.site"},
		{Key: "senhub.location.site", Inherit: true},
		{Key: "senhub.location.site", Inherit: true, Include: map[string]struct{}{"container": {}}},
		{Key: "senhub.location.site", Inherit: true, Exclude: map[string]struct{}{"process": {}}},
	}

	for _, opt := range opts {
		got := groups.SummarizeStream(v, opt)
		want := groups.SummarizeStream(sequentialView{v}, opt)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("summary mismatch for opt %+v:\n got: %+v\nwant: %+v", opt, got, want)
		}
	}
}
