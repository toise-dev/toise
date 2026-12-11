package groups

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

// sliceStreamer is a test Streamer over plain slices, independent of the
// production sliceSource. Its Source methods fail the test: a graph that can
// be streamed must never be listed.
type sliceStreamer struct {
	t         *testing.T
	entities  []model.Entity
	relations []model.Relation
	byID      map[model.EntityID]model.Entity
}

func newSliceStreamer(t *testing.T, entities []model.Entity, relations []model.Relation) *sliceStreamer {
	s := &sliceStreamer{t: t, entities: entities, relations: relations, byID: make(map[model.EntityID]model.Entity, len(entities))}
	for _, e := range entities {
		s.byID[e.ID] = e
	}
	return s
}

func (s *sliceStreamer) RangeEntities(fn func(model.Entity) bool) {
	for _, e := range s.entities {
		if !fn(e) {
			return
		}
	}
}

func (s *sliceStreamer) RangeRelations(fn func(model.Relation) bool) {
	for _, r := range s.relations {
		if !fn(r) {
			return
		}
	}
}

func (s *sliceStreamer) Entity(id model.EntityID) (model.Entity, bool) {
	e, ok := s.byID[id]
	return e, ok
}

func (s *sliceStreamer) ListEntities(typ string) []model.Entity {
	s.t.Fatalf("ListEntities(%q) called on a streamable source", typ)
	return nil
}

func (s *sliceStreamer) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	s.t.Fatalf("ListRelations(%q, %s, %s) called on a streamable source", typ, from, to)
	return nil
}

func relationTypePools() (placement, other []string) {
	for _, rt := range []string{"runs_on", "scheduled_on", "installed_on", "bound_to", "listens_on", "has_interface", "has_route", "hosts", "contains", "depends_on", "connects_to"} {
		if _, ok := model.PlacementChild(rt); ok {
			placement = append(placement, rt)
		} else {
			other = append(other, rt)
		}
	}
	return placement, other
}

func randomGraph(rnd *rand.Rand) ([]model.Entity, []model.Relation) {
	placement, other := relationTypePools()
	types := []string{"host", "container", "process", "service.instance"}
	n := 1 + rnd.IntN(60)
	entities := make([]model.Entity, 0, n)
	ids := make([]model.EntityID, 0, n)
	for i := 0; i < n; i++ {
		id := model.EntityID(fmt.Sprintf("e%d", i))
		e := model.Entity{ID: id, Type: types[rnd.IntN(len(types))]}
		if rnd.IntN(2) == 0 {
			e.Attributes = []model.KeyValue{{Key: "k", Value: model.StringValue(fmt.Sprintf("v%d", rnd.IntN(4)))}}
		}
		entities = append(entities, e)
		ids = append(ids, id)
	}
	relations := make([]model.Relation, 0, n)
	for i := rnd.IntN(n + 1); i > 0; i-- {
		from, to := ids[rnd.IntN(len(ids))], ids[rnd.IntN(len(ids))]
		if rnd.IntN(8) == 0 {
			from = model.EntityID("not-live")
		}
		if rnd.IntN(8) == 0 {
			to = model.EntityID("not-live")
		}
		pool := other
		if rnd.IntN(2) == 0 {
			pool = placement
		}
		relations = append(relations, model.Relation{Type: pool[rnd.IntN(len(pool))], From: from, To: to})
	}
	return entities, relations
}

// referenceGroupValues is the pre-streaming groupValues, kept verbatim so the
// streaming path is checked against the behavior it replaced.
func referenceGroupValues(byID map[model.EntityID]model.Entity, relations []model.Relation, opt Options) (values map[model.EntityID]string, own map[model.EntityID]bool) {
	values = make(map[model.EntityID]string, len(byID))
	own = make(map[model.EntityID]bool, len(byID))
	for id, e := range byID {
		if v, ok := e.GroupValue(opt.Key); ok {
			values[id] = v
			own[id] = true
		}
	}
	if !opt.Inherit {
		return values, own
	}

	parents := map[model.EntityID][]model.EntityID{}
	children := map[model.EntityID][]model.EntityID{}
	for _, r := range relations {
		childIsFrom, ok := model.PlacementChild(r.Type)
		if !ok {
			continue
		}
		child, parent := r.To, r.From
		if childIsFrom {
			child, parent = r.From, r.To
		}
		if child == parent || own[child] {
			continue
		}
		if _, ok := byID[child]; !ok {
			continue
		}
		if _, ok := byID[parent]; !ok {
			continue
		}
		parents[child] = append(parents[child], parent)
		children[parent] = append(children[parent], child)
	}
	hash := make(map[model.EntityID]string, len(parents))
	for _, ps := range parents {
		for _, p := range ps {
			if _, done := hash[p]; !done {
				hash[p] = byID[p].IdentityHash()
			}
		}
	}

	frontier := make([]model.EntityID, 0, len(values))
	for id := range values {
		frontier = append(frontier, id)
	}
	for len(frontier) > 0 {
		reached := map[model.EntityID]struct{}{}
		for _, p := range frontier {
			for _, c := range children[p] {
				if _, has := values[c]; !has {
					reached[c] = struct{}{}
				}
			}
		}
		settled := make(map[model.EntityID]string, len(reached))
		for c := range reached {
			best, bestValue := "", ""
			for _, p := range parents[c] {
				v, ok := values[p]
				if ok && (best == "" || hash[p] < best) {
					best, bestValue = hash[p], v
				}
			}
			settled[c] = bestValue
		}
		frontier = frontier[:0]
		for c, v := range settled {
			values[c] = v
			frontier = append(frontier, c)
		}
	}
	return values, own
}

// referenceSummarize is the pre-streaming Summarize, kept verbatim.
func referenceSummarize(entities []model.Entity, relations []model.Relation, opt Options) Summary {
	byID := make(map[model.EntityID]model.Entity, len(entities))
	for _, e := range entities {
		byID[e.ID] = e
	}
	values, own := referenceGroupValues(byID, relations, opt)

	byType := map[string]map[string]int{}
	direct := map[string]int{}
	internal := map[string]int{}
	totalEntities := 0
	for _, e := range entities {
		if !opt.counted(e) {
			continue
		}
		v := values[e.ID]
		if byType[v] == nil {
			byType[v] = map[string]int{}
		}
		byType[v][model.PublicType(e.Type)]++
		if own[e.ID] {
			direct[v]++
		}
		totalEntities++
	}

	links := map[[2]string]map[string]int{}
	totalRelations := 0
	for _, r := range relations {
		from, okFrom := byID[r.From]
		to, okTo := byID[r.To]
		if !okFrom || !okTo || !opt.counted(from) || !opt.counted(to) {
			continue
		}
		totalRelations++
		fv, tv := values[r.From], values[r.To]
		if fv == tv {
			internal[fv]++
			continue
		}
		k := [2]string{fv, tv}
		if links[k] == nil {
			links[k] = map[string]int{}
		}
		links[k][r.Type]++
	}

	return Assemble(opt.Key, byType, direct, internal, links, totalEntities, totalRelations)
}

func TestSummarizeStreamMatchesSummarize(t *testing.T) {
	if p, o := relationTypePools(); len(p) == 0 || len(o) == 0 {
		t.Fatalf("relation type pools: placement=%v other=%v", p, o)
	}
	optionSets := []Options{
		{Key: "k"},
		{Key: "k", Inherit: true},
		{Key: "k", Inherit: true, Include: map[string]struct{}{"host": {}, "container": {}}},
		{Key: "k", Inherit: true, Exclude: map[string]struct{}{"process": {}}},
	}
	for seed := uint64(0); seed < 200; seed++ {
		rnd := rand.New(rand.NewPCG(seed, seed))
		entities, relations := randomGraph(rnd)
		src := newSliceStreamer(t, entities, relations)
		for _, opt := range optionSets {
			want := referenceSummarize(entities, relations, opt)
			if got := SummarizeStream(src, opt); !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d opt %+v: SummarizeStream = %+v, referenceSummarize = %+v", seed, opt, got, want)
			}
			if got := Summarize(entities, relations, opt); !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d opt %+v: Summarize = %+v, referenceSummarize = %+v", seed, opt, got, want)
			}
		}
	}
}

func TestSummarizeStreamNoListing(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	entities, relations := randomGraph(rnd)
	opt := Options{Key: "k", Inherit: true}
	want := referenceSummarize(entities, relations, opt)
	got := SummarizeFrom(newSliceStreamer(t, entities, relations), opt)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SummarizeFrom = %+v, referenceSummarize = %+v", got, want)
	}
}
