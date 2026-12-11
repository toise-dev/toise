// Package groups counts entities per value of one attribute, and relations
// within and between the resulting groups.
package groups

import (
	"cmp"
	"slices"

	"github.com/toise-dev/toise/internal/model"
)

// Options configures Summarize. Include and Exclude hold stored type names; a
// nil Include means every type.
type Options struct {
	Key     string
	Inherit bool
	Include map[string]struct{}
	Exclude map[string]struct{}
}

type TypeCount struct {
	Type  string
	Count int
}

type Group struct {
	Value             string
	Count             int
	Direct            int
	ByType            []TypeCount
	InternalRelations int
}

type Link struct {
	From, To string
	Count    int
	ByType   []TypeCount
}

type Summary struct {
	Key            string
	TotalEntities  int
	TotalRelations int
	Groups         []Group
	Links          []Link
}

// Streamer exposes a graph as walkable in place. RangeEntities and
// RangeRelations visit every live entity and every relation once, in any
// order, stopping early when fn returns false; Entity answers a live entity
// by id.
type Streamer interface {
	RangeEntities(fn func(model.Entity) bool)
	RangeRelations(fn func(model.Relation) bool)
	Entity(id model.EntityID) (model.Entity, bool)
}

func sortedTypeCounts(tc map[string]int) []TypeCount {
	out := make([]TypeCount, 0, len(tc))
	for t, c := range tc {
		out = append(out, TypeCount{Type: t, Count: c})
	}
	slices.SortFunc(out, func(a, b TypeCount) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Type, b.Type)
	})
	return out
}

// Assemble builds the final Summary from counted buckets: byType[value] holds
// public type counts, links[{from,to}] holds relation type counts.
func Assemble(key string, byType map[string]map[string]int, direct, internal map[string]int, links map[[2]string]map[string]int, totalEntities, totalRelations int) Summary {
	s := Summary{Key: key, TotalEntities: totalEntities, TotalRelations: totalRelations, Groups: []Group{}, Links: []Link{}}
	for v, tc := range byType {
		count := 0
		for _, c := range tc {
			count += c
		}
		s.Groups = append(s.Groups, Group{Value: v, Count: count, Direct: direct[v], ByType: sortedTypeCounts(tc), InternalRelations: internal[v]})
	}
	for k, tc := range links {
		count := 0
		for _, c := range tc {
			count += c
		}
		s.Links = append(s.Links, Link{From: k[0], To: k[1], Count: count, ByType: sortedTypeCounts(tc)})
	}
	slices.SortFunc(s.Groups, func(a, b Group) int {
		if (a.Value == "") != (b.Value == "") {
			if a.Value == "" {
				return 1
			}
			return -1
		}
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Value, b.Value)
	})
	slices.SortFunc(s.Links, func(a, b Link) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		if c := cmp.Compare(a.From, b.From); c != 0 {
			return c
		}
		return cmp.Compare(a.To, b.To)
	})
	return s
}

func (o Options) counted(e model.Entity) bool {
	if o.Include != nil {
		if _, ok := o.Include[e.Type]; !ok {
			return false
		}
	}
	_, excluded := o.Exclude[e.Type]
	return !excluded
}

// groupState is the group value an entity ends up in; own marks entities
// that carry the value themselves rather than inheriting it.
type groupState struct {
	value string
	own   bool
}

// inheritValues settles, for every live entity without a value of its own,
// the value inherited over placement edges, adding entries to state. The
// adjacency and fingerprints are keyed by entity id only, so no entity is
// copied while walking.
func inheritValues(src Streamer, state map[model.EntityID]groupState) {
	parents := map[model.EntityID][]model.EntityID{}
	children := map[model.EntityID][]model.EntityID{}
	src.RangeRelations(func(r model.Relation) bool {
		childIsFrom, ok := model.PlacementChild(r.Type)
		if !ok {
			return true
		}
		child, parent := r.To, r.From
		if childIsFrom {
			child, parent = r.From, r.To
		}
		if child == parent {
			return true
		}
		if gs, has := state[child]; has && gs.own {
			return true
		}
		if _, live := src.Entity(child); !live {
			return true
		}
		if _, live := src.Entity(parent); !live {
			return true
		}
		parents[child] = append(parents[child], parent)
		children[parent] = append(children[parent], child)
		return true
	})
	hash := make(map[model.EntityID]string, len(parents))
	for _, ps := range parents {
		for _, p := range ps {
			if _, done := hash[p]; !done {
				if pe, live := src.Entity(p); live {
					hash[p] = pe.IdentityHash()
				}
			}
		}
	}

	// A breadth-first walk out of the entities that carry the value: a child
	// is settled in the layer that first reaches it, from whichever of its
	// parents already hold a value then, the smallest fingerprint winning. The
	// layers make the answer independent of map order, and every child and
	// every placement edge is visited once, cycles included.
	frontier := make([]model.EntityID, 0, len(state))
	for id := range state {
		frontier = append(frontier, id)
	}
	for len(frontier) > 0 {
		reached := map[model.EntityID]struct{}{}
		for _, p := range frontier {
			for _, c := range children[p] {
				if _, has := state[c]; !has {
					reached[c] = struct{}{}
				}
			}
		}
		settled := make(map[model.EntityID]string, len(reached))
		for c := range reached {
			best, bestValue := "", ""
			for _, p := range parents[c] {
				gs, ok := state[p]
				if ok && (best == "" || hash[p] < best) {
					best, bestValue = hash[p], gs.value
				}
			}
			settled[c] = bestValue
		}
		frontier = frontier[:0]
		for c, v := range settled {
			state[c] = groupState{value: v}
			frontier = append(frontier, c)
		}
	}
}

// SummarizeStream returns exactly what Summarize returns for the same graph,
// walking src in place. Its working state is one entry per entity that has or
// inherits a value, the placement adjacency, and the counters — never a copy
// of the entities or relations. Membership is decided on the whole graph,
// whatever opt later counts, so an excluded host still passes its value to
// what runs on it.
func SummarizeStream(src Streamer, opt Options) Summary {
	state := make(map[model.EntityID]groupState)
	src.RangeEntities(func(e model.Entity) bool {
		if v, ok := e.GroupValue(opt.Key); ok {
			state[e.ID] = groupState{value: v, own: true}
		}
		return true
	})
	if opt.Inherit {
		inheritValues(src, state)
	}

	byType := map[string]map[string]int{}
	direct := map[string]int{}
	internal := map[string]int{}
	totalEntities := 0
	src.RangeEntities(func(e model.Entity) bool {
		if !opt.counted(e) {
			return true
		}
		v := state[e.ID].value
		if byType[v] == nil {
			byType[v] = map[string]int{}
		}
		byType[v][model.PublicType(e.Type)]++
		if state[e.ID].own {
			direct[v]++
		}
		totalEntities++
		return true
	})

	links := map[[2]string]map[string]int{}
	totalRelations := 0
	src.RangeRelations(func(r model.Relation) bool {
		from, okFrom := src.Entity(r.From)
		if !okFrom || !opt.counted(from) {
			return true
		}
		to, okTo := src.Entity(r.To)
		if !okTo || !opt.counted(to) {
			return true
		}
		totalRelations++
		fv, tv := state[r.From].value, state[r.To].value
		if fv == tv {
			internal[fv]++
			return true
		}
		k := [2]string{fv, tv}
		if links[k] == nil {
			links[k] = map[string]int{}
		}
		links[k][r.Type]++
		return true
	})

	return Assemble(opt.Key, byType, direct, internal, links, totalEntities, totalRelations)
}

// sliceSource adapts the legacy slice API to Streamer. Building byID once is
// acceptable only on this path: the caller already holds the copies.
type sliceSource struct {
	entities  []model.Entity
	relations []model.Relation
	byID      map[model.EntityID]model.Entity
}

func newSliceSource(entities []model.Entity, relations []model.Relation) *sliceSource {
	byID := make(map[model.EntityID]model.Entity, len(entities))
	for _, e := range entities {
		byID[e.ID] = e
	}
	return &sliceSource{entities: entities, relations: relations, byID: byID}
}

func (s *sliceSource) RangeEntities(fn func(model.Entity) bool) {
	for _, e := range s.entities {
		if !fn(e) {
			return
		}
	}
}

func (s *sliceSource) RangeRelations(fn func(model.Relation) bool) {
	for _, r := range s.relations {
		if !fn(r) {
			return
		}
	}
}

func (s *sliceSource) Entity(id model.EntityID) (model.Entity, bool) {
	e, ok := s.byID[id]
	return e, ok
}

// Summarize groups the live entities of a graph by opt.Key and counts the
// entities and relations that opt counts. Every group's Count adds up to
// TotalEntities; every InternalRelations and Link Count adds up to
// TotalRelations.
func Summarize(entities []model.Entity, relations []model.Relation, opt Options) Summary {
	return SummarizeStream(newSliceSource(entities, relations), opt)
}

// Source is the graph a summary is read from.
type Source interface {
	ListEntities(typ string) []model.Entity
	ListRelations(typ string, from, to model.EntityID) []model.Relation
}

// Counted is a Source that keeps ingestion-time counters and can answer some
// summaries without listing the graph.
type Counted interface {
	GroupSummaryCounted(opt Options) (Summary, bool)
}

// SummarizeFrom answers from the counters when the source keeps them for these
// options, and otherwise streams the graph when it can, listing the whole
// graph only as a last resort.
func SummarizeFrom(src Source, opt Options) Summary {
	if c, ok := src.(Counted); ok {
		if s, ok := c.GroupSummaryCounted(opt); ok {
			return s
		}
	}
	if l, ok := src.(interface{ Listing() Source }); ok {
		src = l.Listing()
	}
	if s, ok := src.(Streamer); ok {
		return SummarizeStream(s, opt)
	}
	return Summarize(src.ListEntities(""), src.ListRelations("", "", ""), opt)
}
