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

// groupValues returns each entity's group value and the set of entities that
// carry it themselves. Membership is decided on the whole graph, whatever is
// later counted, so an excluded host still passes its value to what runs on it.
func groupValues(byID map[model.EntityID]model.Entity, relations []model.Relation, opt Options) (values map[model.EntityID]string, own map[model.EntityID]bool) {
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

	// A breadth-first walk out of the entities that carry the value: a child
	// is settled in the layer that first reaches it, from whichever of its
	// parents already hold a value then, the smallest fingerprint winning. The
	// layers make the answer independent of map order, and every child and
	// every placement edge is visited once, cycles included.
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

// Summarize groups the live entities of a graph by opt.Key and counts the
// entities and relations that opt counts. Every group's Count adds up to
// TotalEntities; every InternalRelations and Link Count adds up to
// TotalRelations.
func Summarize(entities []model.Entity, relations []model.Relation, opt Options) Summary {
	byID := make(map[model.EntityID]model.Entity, len(entities))
	for _, e := range entities {
		byID[e.ID] = e
	}
	values, own := groupValues(byID, relations, opt)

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
// options, and otherwise lists the whole graph.
func SummarizeFrom(src Source, opt Options) Summary {
	if c, ok := src.(Counted); ok {
		if s, ok := c.GroupSummaryCounted(opt); ok {
			return s
		}
	}
	if l, ok := src.(interface{ Listing() Source }); ok {
		src = l.Listing()
	}
	return Summarize(src.ListEntities(""), src.ListRelations("", "", ""), opt)
}
