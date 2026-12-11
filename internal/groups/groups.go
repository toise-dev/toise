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

// uniqueEntities may be implemented by a Streamer whose RangeEntities never
// yields the same id twice (a snapshot keyed by id). Reporting true lets the
// index skip the duplicate-id lookup on every entity. Legacy slices do not
// implement it.
type uniqueEntities interface {
	UniqueEntityIDs() bool
}

// streamIndex is the dense working state for one stream walk: every live
// entity id gets an int32 index, and per-index state lives in flat slices.
type streamIndex struct {
	ids      []model.EntityID
	byID     map[model.EntityID]int32
	valueOf  []int32 // index into values; -1 = no value (reads as "")
	own      []bool  // carries its own value rather than an inherited one
	counted  []bool  // per id; the last visit wins
	values   []string
	valueAt  map[string]int32
	types    []string
	typeOf   []int32 // per index, fast path only (unique ids); nil otherwise
	visitEnt []int32 // one entry per entity visit, in visit order
	visitTyp []int32 // index into types, per visit
	visitCnt []bool  // per visit
}

func indexStream(src Streamer, opt Options) *streamIndex {
	capEnts := 0
	if sh, ok := src.(sizeHinter); ok {
		if n, _ := sh.StreamSizes(); n > 0 {
			capEnts = n
		}
	}
	unique := false
	if ue, ok := src.(uniqueEntities); ok {
		unique = ue.UniqueEntityIDs()
	}
	ix := &streamIndex{
		byID:    make(map[model.EntityID]int32, capEnts),
		valueAt: make(map[string]int32),
		ids:     make([]model.EntityID, 0, capEnts),
		valueOf: make([]int32, 0, capEnts),
		own:     make([]bool, 0, capEnts),
		counted: make([]bool, 0, capEnts),
	}
	if !unique {
		ix.visitEnt = make([]int32, 0, capEnts)
		ix.visitTyp = make([]int32, 0, capEnts)
		ix.visitCnt = make([]bool, 0, capEnts)
	} else {
		ix.typeOf = make([]int32, 0, capEnts)
	}
	typeAt := make(map[string]int32)
	spellings := model.KeySpellings(opt.Key)
	if unique {
		// Fast path: ids are unique, so there is no prior index to look up;
		// per-index state is final on first write and no visit slices exist.
		src.RangeEntities(func(e model.Entity) bool {
			i := int32(len(ix.ids)) // #nosec G115 -- 2^31 live entities would need terabytes of heap first
			ix.byID[e.ID] = i
			ix.ids = append(ix.ids, e.ID)
			if v, has := e.GroupValueIn(spellings); has {
				ix.valueOf = append(ix.valueOf, ix.valueIndex(v))
				ix.own = append(ix.own, true)
			} else {
				ix.valueOf = append(ix.valueOf, -1)
				ix.own = append(ix.own, false)
			}
			ix.counted = append(ix.counted, opt.counted(e))
			t := model.PublicType(e.Type)
			ti, ok := typeAt[t]
			if !ok {
				ti = int32(len(ix.types)) // #nosec G115 -- entity types are a small registry
				typeAt[t] = ti
				ix.types = append(ix.types, t)
			}
			ix.typeOf = append(ix.typeOf, ti)
			return true
		})
		return ix
	}
	src.RangeEntities(func(e model.Entity) bool {
		i, ok := ix.byID[e.ID]
		if !ok {
			i = int32(len(ix.ids)) // #nosec G115 -- 2^31 live entities would need terabytes of heap first
			ix.byID[e.ID] = i
			ix.ids = append(ix.ids, e.ID)
			ix.valueOf = append(ix.valueOf, -1)
			ix.own = append(ix.own, false)
			ix.counted = append(ix.counted, false)
		}
		if v, has := e.GroupValueIn(spellings); has {
			ix.valueOf[i] = ix.valueIndex(v)
			ix.own[i] = true
		}
		cnt := opt.counted(e)
		ix.counted[i] = cnt
		t := model.PublicType(e.Type)
		ti, ok := typeAt[t]
		if !ok {
			ti = int32(len(ix.types)) // #nosec G115 -- entity types are a small registry
			typeAt[t] = ti
			ix.types = append(ix.types, t)
		}
		ix.visitEnt = append(ix.visitEnt, i)
		ix.visitTyp = append(ix.visitTyp, ti)
		ix.visitCnt = append(ix.visitCnt, cnt)
		return true
	})
	return ix
}

// relEdges holds the placement edges kept for inheritance (as child/parent
// index pairs) and the countable relation triples, all as flat int32 slices.
type relEdges struct {
	child, parent []int32
	from, to, rel []int32
	relTypes      []string
}

func collectRelations(src Streamer, ix *streamIndex, opt Options) *relEdges {
	capRels := 0
	if sh, ok := src.(sizeHinter); ok {
		if _, n := sh.StreamSizes(); n > 0 {
			capRels = n
		}
	}
	re := &relEdges{
		from: make([]int32, 0, capRels),
		to:   make([]int32, 0, capRels),
		rel:  make([]int32, 0, capRels),
	}
	relAt := make(map[string]int32)
	src.RangeRelations(func(r model.Relation) bool {
		fi, okF := ix.byID[r.From]
		ti, okT := ix.byID[r.To]
		if opt.Inherit {
			if childIsFrom, ok := model.PlacementChild(r.Type); ok {
				child, parent := r.To, r.From
				ci, pi, okC, okP := ti, fi, okT, okF
				if childIsFrom {
					child, parent = r.From, r.To
					ci, pi, okC, okP = fi, ti, okF, okT
				}
				if child != parent && okC && okP && !ix.own[ci] {
					re.child = append(re.child, ci)
					re.parent = append(re.parent, pi)
				}
			}
		}
		if !okF || !ix.counted[fi] {
			return true
		}
		if !okT || !ix.counted[ti] {
			return true
		}
		ri, ok := relAt[r.Type]
		if !ok {
			ri = int32(len(re.relTypes)) // #nosec G115 -- relation types are a small registry
			relAt[r.Type] = ri
			re.relTypes = append(re.relTypes, r.Type)
		}
		re.from = append(re.from, fi)
		re.to = append(re.to, ti)
		re.rel = append(re.rel, ri)
		return true
	})
	return re
}

// inheritIndexed settles, for every live entity without a value of its own,
// the value inherited over placement edges, writing into ix.valueOf. It is
// the same breadth-first layered walk as before, over CSR adjacency.
func inheritIndexed(src Streamer, ix *streamIndex, re *relEdges) {
	if len(re.child) == 0 {
		return
	}
	n := int32(len(ix.ids)) // #nosec G115 -- 2^31 live entities would need terabytes of heap first

	// Order-preserving CSR: parents of each child, children of each parent.
	// The offset arrays double as fill cursors: after the prefix sum each
	// slot holds the start of its row; the forward fill bumps it to the row's
	// end, and a one-slot right shift restores standard CSR offsets — so no
	// separate cursor array is needed per adjacency.
	pcOff := make([]int32, n+1)
	cpOff := make([]int32, n+1)
	for _, c := range re.child {
		pcOff[c+1]++
	}
	for _, p := range re.parent {
		cpOff[p+1]++
	}
	for i := int32(0); i < n; i++ {
		pcOff[i+1] += pcOff[i]
		cpOff[i+1] += cpOff[i]
	}
	pcNodes := make([]int32, len(re.child))
	cpNodes := make([]int32, len(re.parent))
	for i, c := range re.child {
		pcNodes[pcOff[c]] = re.parent[i]
		pcOff[c]++
	}
	for i, p := range re.parent {
		cpNodes[cpOff[p]] = re.child[i]
		cpOff[p]++
	}
	for i := n; i > 0; i-- {
		pcOff[i] = pcOff[i-1]
		cpOff[i] = cpOff[i-1]
	}
	pcOff[0], cpOff[0] = 0, 0

	hash := make(map[int32]string)
	mark := make([]int32, n)
	var frontier, settled, newVal []int32
	for i := int32(0); i < n; i++ {
		if ix.valueOf[i] >= 0 {
			frontier = append(frontier, i)
		}
	}
	layer := int32(1)
	for len(frontier) > 0 {
		settled = settled[:0]
		for _, p := range frontier {
			for k := cpOff[p]; k < cpOff[p+1]; k++ {
				c := cpNodes[k]
				if ix.valueOf[c] < 0 && mark[c] != layer {
					mark[c] = layer
					settled = append(settled, c)
				}
			}
		}
		// Values are computed against the start-of-layer state and assigned
		// only afterwards, so same-layer settlements are never visible.
		newVal = newVal[:0]
		for _, c := range settled {
			best := ""
			bestVal := int32(-1)
			have := false
			for k := pcOff[c]; k < pcOff[c+1]; k++ {
				p := pcNodes[k]
				if ix.valueOf[p] < 0 {
					continue
				}
				h, cached := hash[p]
				if !cached {
					if pe, live := src.Entity(ix.ids[p]); live {
						h = pe.IdentityHash()
					}
					hash[p] = h
				}
				if !have || h < best {
					best, bestVal, have = h, ix.valueOf[p], true
				}
			}
			if !have {
				bestVal = ix.valueIndex("")
			}
			newVal = append(newVal, bestVal)
		}
		for k, c := range settled {
			ix.valueOf[c] = newVal[k]
		}
		frontier = append(frontier[:0], settled...)
		layer++
	}
}

// SummarizeStream returns exactly what Summarize returns for the same graph,
// walking src in place. Its working state is a dense int32 index per live
// entity id plus flat slices for per-visit state, placement edges and
// relation triples — never a copy of the entities or relations. Membership
// is decided on the whole graph, whatever opt later counts, so an excluded
// host still passes its value to what runs on it.
func SummarizeStream(src Streamer, opt Options) Summary {
	ix := indexStream(src, opt)
	re := collectRelations(src, ix, opt)
	if opt.Inherit {
		inheritIndexed(src, ix, re)
	}

	val := func(i int32) string {
		if ix.valueOf[i] < 0 {
			return ""
		}
		return ix.values[ix.valueOf[i]]
	}

	byType := map[string]map[string]int{}
	direct := map[string]int{}
	internal := map[string]int{}
	totalEntities := 0
	if ix.visitEnt == nil {
		// Fast path (unique ids): one visit per index, so walk indices.
		for i := int32(0); i < int32(len(ix.ids)); i++ {
			if !ix.counted[i] {
				continue
			}
			v := val(i)
			if byType[v] == nil {
				byType[v] = map[string]int{}
			}
			byType[v][ix.types[ix.typeOf[i]]]++
			if ix.own[i] {
				direct[v]++
			}
			totalEntities++
		}
	} else {
		for vi, i := range ix.visitEnt {
			if !ix.visitCnt[vi] {
				continue
			}
			v := val(i)
			if byType[v] == nil {
				byType[v] = map[string]int{}
			}
			byType[v][ix.types[ix.visitTyp[vi]]]++
			if ix.own[i] {
				direct[v]++
			}
			totalEntities++
		}
	}

	links := map[[2]string]map[string]int{}
	totalRelations := 0
	for k := range re.from {
		totalRelations++
		fv, tv := val(re.from[k]), val(re.to[k])
		if fv == tv {
			internal[fv]++
			continue
		}
		pair := [2]string{fv, tv}
		if links[pair] == nil {
			links[pair] = map[string]int{}
		}
		links[pair][re.relTypes[re.rel[k]]]++
	}

	return Assemble(opt.Key, byType, direct, internal, links, totalEntities, totalRelations)
}

func (ix *streamIndex) valueIndex(v string) int32 {
	if i, ok := ix.valueAt[v]; ok {
		return i
	}
	i := int32(len(ix.values)) // #nosec G115 -- distinct group values, a few per key in practice; an int32 table holds 2^31
	ix.valueAt[v] = i
	ix.values = append(ix.values, v)
	return i
}

// sizeHinter may be implemented by a Streamer so working state can be
// allocated once at the right size. The returned values are hints only and
// are never trusted for correctness.
type sizeHinter interface {
	StreamSizes() (entities, relations int)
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
