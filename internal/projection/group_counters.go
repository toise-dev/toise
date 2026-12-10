package projection

import (
	"slices"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

// relKey identifies a relation bucket inside a (fromValue, toValue) pair.
type relKey struct {
	relType  string
	fromType string
	toType   string
}

// keyCounters holds the ingestion-time counters for one tracked governance
// key. ents counts live entities per value and stored type; rels counts
// relations whose both endpoints are live entities.
type keyCounters struct {
	ents map[string]map[string]int
	rels map[[2]string]map[relKey]int
}

// groupCounters maintains per-key counters updated at ingestion so that
// GroupSummaryCounted with inherit=false is O(groups+links) instead of a full
// graph copy.
type groupCounters struct {
	keys       []string
	spellings  [][]string
	byKey      map[string]*keyCounters
	storedKeys map[string][][]string // type -> stored keys per gc.spellings index

	// scratch buffers, reused under the graph's write lock
	bufOld   []string
	bufNew   []string
	bufFrom  []string
	bufTo    []string
	bufFrom2 []string
	bufTo2   []string
	changed  []bool
}

func newGroupCounters() groupCounters {
	gc := groupCounters{
		byKey:      map[string]*keyCounters{},
		storedKeys: map[string][][]string{},
	}
	for _, a := range model.GovernanceAttributes() {
		if _, done := gc.byKey[a.Key]; done {
			continue
		}
		gc.keys = append(gc.keys, a.Key)
		gc.spellings = append(gc.spellings, model.KeySpellings(a.Key))
		gc.byKey[a.Key] = &keyCounters{
			ents: map[string]map[string]int{},
			rels: map[[2]string]map[relKey]int{},
		}
	}
	return gc
}

// storedKeysFor returns the per-spelling stored keys for typ, computed once.
func (gc *groupCounters) storedKeysFor(typ string) [][]string {
	if sks, ok := gc.storedKeys[typ]; ok {
		return sks
	}
	sks := make([][]string, len(gc.spellings))
	for i, sps := range gc.spellings {
		l := make([]string, len(sps))
		for j, sp := range sps {
			l[j] = model.StoredKey(typ, sp)
		}
		sks[i] = l
	}
	gc.storedKeys[typ] = sks
	return sks
}

func isLive(g *Graph, id model.EntityID) bool {
	_, ok := g.entities[id]
	return ok && !g.deleted[id]
}

// valuesOf computes the group values of all tracked keys for e in one pass,
// indexed like gc.keys. It has the exact semantics of Entity.GroupValue. It
// writes into dst[:0] (grown as needed) and returns it.
func (gc *groupCounters) valuesOf(e model.Entity, dst []string) []string {
	out := dst[:0]
	if cap(out) < len(gc.keys) {
		out = make([]string, len(gc.keys))
	} else {
		out = out[:len(gc.keys)]
	}
	sks := gc.storedKeysFor(e.Type)
	for i := range gc.spellings {
		spellings := gc.spellings[i]
		stored := sks[i]
		out[i] = ""
		for j := range spellings {
			sk := stored[j]
			found := false
			for _, kv := range e.Identity {
				if kv.Key == sk && kv.Value.Display() != "" {
					out[i] = kv.Value.Display()
					found = true
					break
				}
			}
			if found {
				break
			}
			for _, kv := range e.Attributes {
				if kv.Key == sk && kv.Value.Display() != "" {
					out[i] = kv.Value.Display()
					found = true
					break
				}
			}
			if found {
				break
			}
		}
	}
	return out
}

func (gc *groupCounters) changedBuf() []bool {
	if cap(gc.changed) < len(gc.keys) {
		gc.changed = make([]bool, len(gc.keys))
	} else {
		gc.changed = gc.changed[:len(gc.keys)]
		for i := range gc.changed {
			gc.changed[i] = false
		}
	}
	return gc.changed
}

func (kc *keyCounters) addEnt(v, typ string, d int) {
	m := kc.ents[v]
	if m == nil {
		if d <= 0 {
			return
		}
		m = map[string]int{}
		kc.ents[v] = m
	}
	m[typ] += d
	if m[typ] <= 0 {
		delete(m, typ)
		if len(m) == 0 {
			delete(kc.ents, v)
		}
	}
}

func (kc *keyCounters) addRelValues(fromV, toV, fromType, toType, relType string, d int) {
	pair := [2]string{fromV, toV}
	rk := relKey{relType: relType, fromType: fromType, toType: toType}
	m := kc.rels[pair]
	if m == nil {
		if d <= 0 {
			return
		}
		m = map[relKey]int{}
		kc.rels[pair] = m
	}
	m[rk] += d
	if m[rk] <= 0 {
		delete(m, rk)
		if len(m) == 0 {
			delete(kc.rels, pair)
		}
	}
}

// incident visits each relation adjacent to id exactly once (a self-loop
// appears in both adjacency sets).
func incident(g *Graph, id model.EntityID, visit func(r model.Relation)) {
	for rid := range g.out[id] {
		if r, ok := g.relations[rid]; ok {
			visit(r)
		}
	}
	for rid := range g.in[id] {
		if r, ok := g.relations[rid]; ok {
			if r.From == id && r.To == id {
				continue // self-loop already visited from g.out
			}
			visit(r)
		}
	}
}

// endpoints resolves a relation's endpoints with ent substituted for the
// endpoint matching id. It reports whether both endpoints are live; a
// self-loop is always both-endpoints-live when ent itself is (was) live.
func endpoints(g *Graph, r model.Relation, id model.EntityID, ent model.Entity) (from, to model.Entity, ok bool) {
	from, to = ent, ent
	if r.From != id {
		f, live := g.entities[r.From]
		if !live || g.deleted[r.From] {
			return from, to, false
		}
		from = f
	}
	if r.To != id {
		t, live := g.entities[r.To]
		if !live || g.deleted[r.To] {
			return from, to, false
		}
		to = t
	}
	return from, to, true
}

// entityPut maintains the counters around a store of e. hadOld reports that
// old was live before this put; g.entities already contains e and the deleted
// flag is cleared.
func (gc *groupCounters) entityPut(g *Graph, old model.Entity, hadOld bool, e model.Entity) {
	gc.bufNew = gc.valuesOf(e, gc.bufNew)
	newVals := gc.bufNew
	var oldVals []string
	changed := gc.changedBuf()
	if hadOld {
		gc.bufOld = gc.valuesOf(old, gc.bufOld)
		oldVals = gc.bufOld
		same := old.Type == e.Type
		for i := range gc.keys {
			if oldVals[i] != newVals[i] || old.Type != e.Type {
				changed[i] = true
				same = false
			}
		}
		if same {
			return
		}
	} else {
		for i := range gc.keys {
			changed[i] = true
		}
	}
	anyChanged := false
	for i := range gc.keys {
		if !changed[i] {
			continue
		}
		anyChanged = true
		kc := gc.byKey[gc.keys[i]]
		if hadOld {
			kc.addEnt(oldVals[i], old.Type, -1)
		}
		kc.addEnt(newVals[i], e.Type, +1)
	}
	if !anyChanged {
		return
	}
	incident(g, e.ID, func(r model.Relation) {
		var from, to model.Entity
		var ok bool
		if hadOld {
			if from, to, ok = endpoints(g, r, e.ID, old); ok {
				gc.bufFrom = gc.valuesOf(from, gc.bufFrom)
				gc.bufTo = gc.valuesOf(to, gc.bufTo)
				for i := range gc.keys {
					if changed[i] {
						gc.byKey[gc.keys[i]].addRelValues(gc.bufFrom[i], gc.bufTo[i], from.Type, to.Type, r.Type, -1)
					}
				}
			}
		}
		if from, to, ok = endpoints(g, r, e.ID, e); ok {
			gc.bufFrom2 = gc.valuesOf(from, gc.bufFrom2)
			gc.bufTo2 = gc.valuesOf(to, gc.bufTo2)
			for i := range gc.keys {
				if changed[i] {
					gc.byKey[gc.keys[i]].addRelValues(gc.bufFrom2[i], gc.bufTo2[i], from.Type, to.Type, r.Type, +1)
				}
			}
		}
	})
}

// entityDeleted maintains the counters after g.deleted[e.ID] was set; the
// entity's previous values come from e itself.
func (gc *groupCounters) entityDeleted(g *Graph, e model.Entity) {
	gc.bufNew = gc.valuesOf(e, gc.bufNew)
	vals := gc.bufNew
	for i, key := range gc.keys {
		gc.byKey[key].addEnt(vals[i], e.Type, -1)
	}
	incident(g, e.ID, func(r model.Relation) {
		// The entity was live before, so the relation was counted when
		// the other end is live — or for a self-loop, where both ends
		// were e.
		if from, to, ok := endpoints(g, r, e.ID, e); ok {
			gc.bufFrom = gc.valuesOf(from, gc.bufFrom)
			gc.bufTo = gc.valuesOf(to, gc.bufTo)
			for i, key := range gc.keys {
				gc.byKey[key].addRelValues(gc.bufFrom[i], gc.bufTo[i], from.Type, to.Type, r.Type, -1)
			}
		}
	})
}

// relationAdded counts a relation that was not present before; g.relations
// and the adjacency already include it.
func (gc *groupCounters) relationAdded(g *Graph, r model.Relation) {
	if !isLive(g, r.From) || !isLive(g, r.To) {
		return
	}
	from := g.entities[r.From]
	to := g.entities[r.To]
	gc.bufFrom = gc.valuesOf(from, gc.bufFrom)
	gc.bufTo = gc.valuesOf(to, gc.bufTo)
	for i, key := range gc.keys {
		gc.byKey[key].addRelValues(gc.bufFrom[i], gc.bufTo[i], from.Type, to.Type, r.Type, +1)
	}
}

// relationRemoved uncounts a relation that was present before; it is already
// gone from g.relations and the adjacency.
func (gc *groupCounters) relationRemoved(g *Graph, r model.Relation) {
	if !isLive(g, r.From) || !isLive(g, r.To) {
		return
	}
	from := g.entities[r.From]
	to := g.entities[r.To]
	gc.bufFrom = gc.valuesOf(from, gc.bufFrom)
	gc.bufTo = gc.valuesOf(to, gc.bufTo)
	for i, key := range gc.keys {
		gc.byKey[key].addRelValues(gc.bufFrom[i], gc.bufTo[i], from.Type, to.Type, r.Type, -1)
	}
}

func spellingSet(key string) []string {
	s := slices.Clone(model.KeySpellings(key))
	slices.Sort(s)
	return s
}

// GroupSummaryCounted answers a non-inheriting summary for a tracked
// governance key from the ingestion-time counters. It reports false when the
// options require the full-graph path.
func (g *Graph) GroupSummaryCounted(opt groups.Options) (groups.Summary, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if opt.Inherit {
		return groups.Summary{}, false
	}
	want := spellingSet(opt.Key)
	var kc *keyCounters
	for i, k := range g.gc.keys {
		wantK := slices.Clone(g.gc.spellings[i])
		slices.Sort(wantK)
		if slices.Equal(want, wantK) {
			kc = g.gc.byKey[k]
			break
		}
	}
	if kc == nil {
		return groups.Summary{}, false
	}

	counted := func(t string) bool {
		if opt.Include != nil {
			if _, ok := opt.Include[t]; !ok {
				return false
			}
		}
		_, excluded := opt.Exclude[t]
		return !excluded
	}

	byType := map[string]map[string]int{}
	direct := map[string]int{}
	totalEntities := 0
	for v, tc := range kc.ents {
		for t, c := range tc {
			if c <= 0 || !counted(t) {
				continue
			}
			m := byType[v]
			if m == nil {
				m = map[string]int{}
				byType[v] = m
			}
			m[model.PublicType(t)] += c
			if v != "" {
				direct[v] += c
			}
			totalEntities += c
		}
	}

	internal := map[string]int{}
	links := map[[2]string]map[string]int{}
	totalRelations := 0
	for pair, rm := range kc.rels {
		for rk, c := range rm {
			if c <= 0 || !counted(rk.fromType) || !counted(rk.toType) {
				continue
			}
			if pair[0] == pair[1] {
				internal[pair[0]] += c
			} else {
				m := links[pair]
				if m == nil {
					m = map[string]int{}
					links[pair] = m
				}
				m[rk.relType] += c
			}
			totalRelations += c
		}
	}

	return groups.Assemble(opt.Key, byType, direct, internal, links, totalEntities, totalRelations), true
}
