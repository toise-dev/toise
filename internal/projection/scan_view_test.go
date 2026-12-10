package projection

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

var scanEntityTypes = []string{"host", "db", "user"}

var scanRelationTypes = []string{"depends_on", "connects_to"}

// refListEntities reproduces the current Graph.ListEntities behavior straight
// from the graph maps, as the reference the snapshot must match.
func refListEntities(g *Graph, typ string) []model.Entity {
	g.mu.RLock()
	out := make([]model.Entity, 0, len(g.entities))
	for id, e := range g.entities {
		if g.deleted[id] {
			continue
		}
		if typ != "" && e.Type != typ {
			continue
		}
		out = append(out, e)
	}
	g.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// refListEntitiesByFingerprint reproduces the current
// Graph.ListEntitiesByFingerprint behavior straight from the graph maps.
func refListEntitiesByFingerprint(g *Graph, typ string) []model.Entity {
	type keyed struct {
		fp string
		e  model.Entity
	}
	g.mu.RLock()
	keys := make([]keyed, 0, len(g.byHash))
	for fp, id := range g.byHash {
		if g.deleted[id] {
			continue
		}
		e, ok := g.entities[id]
		if !ok || (typ != "" && e.Type != typ) {
			continue
		}
		keys = append(keys, keyed{fp: fp, e: e})
	}
	g.mu.RUnlock()

	sort.Slice(keys, func(i, j int) bool { return keys[i].fp < keys[j].fp })

	out := make([]model.Entity, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.e)
	}
	return out
}

// refListRelations reproduces the current Graph.ListRelations behavior
// straight from the graph maps.
func refListRelations(g *Graph, typ string, from, to model.EntityID) []model.Relation {
	g.mu.RLock()
	out := make([]model.Relation, 0, len(g.relations))
	for _, r := range g.relations {
		if typ != "" && r.Type != typ {
			continue
		}
		if from != "" && r.From != from {
			continue
		}
		if to != "" && r.To != to {
			continue
		}
		out = append(out, r)
	}
	g.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func freshScanEntity(id model.EntityID, typ string, rnd *rand.Rand) model.Entity {
	return model.Entity{
		ID:   id,
		Type: typ,
		Attributes: []model.KeyValue{
			kv("name", string(id)),
			kv("seq", fmt.Sprint(rnd.IntN(1_000_000))),
		},
	}
}

func randomScanRelation(rnd *rand.Rand, ids []model.EntityID) model.Relation {
	rt := scanRelationTypes[rnd.IntN(len(scanRelationTypes))]
	from := ids[rnd.IntN(len(ids))]
	to := ids[rnd.IntN(len(ids))]
	r := model.Relation{
		Type: rt,
		From: from,
		To:   to,
		Attributes: []model.KeyValue{
			kv("weight", fmt.Sprint(rnd.IntN(100))),
		},
	}
	r.ID = model.ComputeRelationID(rt, from, to)
	return r
}

// scanGen generates the event mix used by the scan view tests, keeping just
// enough per-id state to produce meaningful updates and identity changes.
type scanGen struct {
	rnd *rand.Rand
	ids []model.EntityID
	cur map[model.EntityID]model.Entity
}

func newScanGen(seed uint64, ids []model.EntityID) *scanGen {
	return &scanGen{
		rnd: rand.New(rand.NewPCG(seed, 0)),
		ids: ids,
		cur: map[model.EntityID]model.Entity{},
	}
}

func (s *scanGen) next() model.Event {
	id := s.ids[s.rnd.IntN(len(s.ids))]
	typ := scanEntityTypes[s.rnd.IntN(len(scanEntityTypes))]
	switch s.rnd.IntN(10) {
	case 0, 1, 2: // create, or resurrect a previously deleted id
		e := freshScanEntity(id, typ, s.rnd)
		s.cur[id] = e
		return model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: e}}
	case 3, 4: // attribute change
		e, ok := s.cur[id]
		if !ok {
			e = freshScanEntity(id, typ, s.rnd)
		} else {
			e = withAttrs(e, kv("seq", fmt.Sprint(s.rnd.IntN(1_000_000))))
		}
		s.cur[id] = e
		return model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: e}}
	case 5: // identity change, same ID
		e, ok := s.cur[id]
		if !ok {
			e = freshScanEntity(id, typ, s.rnd)
		}
		e = withAttrs(e, kv("name", fmt.Sprintf("%s-renamed-%d", id, s.rnd.IntN(1000))))
		s.cur[id] = e
		return model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityIdentityChanged, Entity: e}}
	case 6: // delete
		delete(s.cur, id)
		return model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: model.Entity{ID: id, Type: typ}}}
	case 7: // unchanged
		e, ok := s.cur[id]
		if !ok {
			e = freshScanEntity(id, typ, s.rnd)
			s.cur[id] = e
		}
		return model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityUnchanged, Entity: e}}
	case 8: // relation added, possibly to unknown endpoints
		return model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded, Relation: randomScanRelation(s.rnd, s.ids)}}
	default: // relation attribute change or removal
		if s.rnd.IntN(2) == 0 {
			return model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAttributeChanged, Relation: randomScanRelation(s.rnd, s.ids)}}
		}
		return model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationRemoved, Relation: randomScanRelation(s.rnd, s.ids)}}
	}
}

func scanIDs(n int) []model.EntityID {
	ids := make([]model.EntityID, n)
	for i := range ids {
		ids[i] = model.EntityID(fmt.Sprintf("e%03d", i))
	}
	return ids
}

func compareScanListings(t *testing.T, g *Graph, v *ScanView, fromID model.EntityID) {
	t.Helper()
	for _, typ := range []string{"", scanEntityTypes[0]} {
		if got, want := v.ListEntities(typ), refListEntities(g, typ); !reflect.DeepEqual(got, want) {
			t.Fatalf("ListEntities(%q) mismatch:\n got: %v\nwant: %v", typ, got, want)
		}
		if got, want := v.ListEntitiesByFingerprint(typ), refListEntitiesByFingerprint(g, typ); !reflect.DeepEqual(got, want) {
			t.Fatalf("ListEntitiesByFingerprint(%q) mismatch:\n got: %v\nwant: %v", typ, got, want)
		}
	}
	if got, want := v.ListRelations("", "", ""), refListRelations(g, "", "", ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListRelations(all) mismatch:\n got: %v\nwant: %v", got, want)
	}
	if got, want := v.ListRelations("", fromID, ""), refListRelations(g, "", fromID, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("ListRelations(from=%q) mismatch:\n got: %v\nwant: %v", fromID, got, want)
	}
}

func TestScanViewMatchesGraph(t *testing.T) {
	ids := scanIDs(300)
	for _, seed := range []uint64{1, 7, 42} {
		g := New()
		gen := newScanGen(seed, ids)
		for i := 0; i < 3000; i++ {
			g.Apply(gen.next())
			compareScanListings(t, g, g.ScanSnapshot(), ids[i%len(ids)])
		}
	}
}

func TestScanViewIsolation(t *testing.T) {
	g := New()
	ids := scanIDs(300)
	gen := newScanGen(99, ids)

	for i := 0; i < 500; i++ {
		g.Apply(gen.next())
	}

	v := g.ScanSnapshot()
	wantEnts := v.ListEntities("")
	wantFP := v.ListEntitiesByFingerprint("")
	wantRels := v.ListRelations("", "", "")

	for i := 0; i < 500; i++ {
		g.Apply(gen.next())
	}

	if got := v.ListEntities(""); !reflect.DeepEqual(got, wantEnts) {
		t.Errorf("stale view ListEntities changed:\n got: %v\nwant: %v", got, wantEnts)
	}
	if got := v.ListEntitiesByFingerprint(""); !reflect.DeepEqual(got, wantFP) {
		t.Errorf("stale view ListEntitiesByFingerprint changed:\n got: %v\nwant: %v", got, wantFP)
	}
	if got := v.ListRelations("", "", ""); !reflect.DeepEqual(got, wantRels) {
		t.Errorf("stale view ListRelations changed:\n got: %v\nwant: %v", got, wantRels)
	}
}

func checkScanSortedEntities(t *testing.T, es []model.Entity) {
	for i := 1; i < len(es); i++ {
		if es[i-1].ID > es[i].ID {
			t.Errorf("ListEntities not sorted by ID: %q before %q", es[i-1].ID, es[i].ID)
			return
		}
	}
}

func checkScanSortedByFingerprint(t *testing.T, es []model.Entity) {
	for i := 1; i < len(es); i++ {
		if es[i-1].IdentityHash() > es[i].IdentityHash() {
			t.Errorf("ListEntitiesByFingerprint not sorted by fp: %q before %q", es[i-1].ID, es[i].ID)
			return
		}
	}
}

func checkScanSortedRelations(t *testing.T, rs []model.Relation) {
	for i := 1; i < len(rs); i++ {
		if rs[i-1].ID > rs[i].ID {
			t.Errorf("ListRelations not sorted by ID: %q before %q", rs[i-1].ID, rs[i].ID)
			return
		}
	}
}

func checkScanConsistent(t *testing.T, rs []model.Relation) {
	for _, r := range rs {
		if r.ID == "" {
			t.Errorf("relation listed with invalid ID: %+v", r)
			return
		}
	}
}

func TestScanViewConcurrent(t *testing.T) {
	g := New()
	ids := scanIDs(300)
	gen := newScanGen(2024, ids)

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		defer close(done)
		for i := 0; i < 5000; i++ {
			g.Apply(gen.next())
		}
	}()

	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			v := g.ScanSnapshot()
			checkScanSortedEntities(t, v.ListEntities(""))
			checkScanSortedByFingerprint(t, v.ListEntitiesByFingerprint(""))
			rs := v.ListRelations("", "", "")
			checkScanSortedRelations(t, rs)
			checkScanConsistent(t, rs)
		}
	}()

	wg.Wait()
	compareScanListings(t, g, g.ScanSnapshot(), ids[0])
}
