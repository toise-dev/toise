package projection

import (
	"sort"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/pmap"
)

// scanState is the writer-side working version of the scan snapshot. It is
// mutated only while g.mu is held for writing. fps mirrors g.byHash
// (fingerprint -> entity id) so the snapshot can list entities in
// fingerprint order exactly like the reference, including the case where
// several live entities share one identity fingerprint.
type scanState struct {
	ents pmap.Map[model.EntityID, model.Entity]
	rels pmap.Map[model.RelationID, model.Relation]
	fps  pmap.Map[string, model.EntityID]
}

// ScanView is an immutable, point-in-time view of the live entities and of
// the relations. Both halves are captured at the same instant, so a reader
// never observes a half-applied event.
type ScanView struct {
	ents pmap.Map[model.EntityID, model.Entity]
	rels pmap.Map[model.RelationID, model.Relation]
	fps  pmap.Map[string, model.EntityID]
}

// scanPutEntity records a live entity (stored or replaced). The caller must
// hold g.mu for writing.
func (g *Graph) scanPutEntity(e model.Entity) {
	g.scan.ents = g.scan.ents.Set(e.ID, e)
}

// scanDeleteEntity removes an entity that is no longer live. The caller must
// hold g.mu for writing.
func (g *Graph) scanDeleteEntity(id model.EntityID) {
	g.scan.ents = g.scan.ents.Delete(id)
}

// scanSetFP mirrors a write to g.byHash in the scan snapshot. The caller must
// hold g.mu for writing.
func (g *Graph) scanSetFP(fp string, id model.EntityID) {
	g.scan.fps = g.scan.fps.Set(fp, id)
}

// scanDeleteFP mirrors a delete from g.byHash in the scan snapshot. The
// caller must hold g.mu for writing.
func (g *Graph) scanDeleteFP(fp string) {
	g.scan.fps = g.scan.fps.Delete(fp)
}

// scanPutRelation records a relation (stored or replaced). The caller must
// hold g.mu for writing.
func (g *Graph) scanPutRelation(r model.Relation) {
	g.scan.rels = g.scan.rels.Set(r.ID, r)
}

// scanDeleteRelation removes a relation. The caller must hold g.mu for
// writing.
func (g *Graph) scanDeleteRelation(id model.RelationID) {
	g.scan.rels = g.scan.rels.Delete(id)
}

// publishScan makes the current scan state visible to lock-free readers. It
// must run at the end of each Apply, still under the write lock, so that a
// published view is never a mix of two applies.
func (g *Graph) publishScan() {
	v := &ScanView{ents: g.scan.ents.Freeze(), rels: g.scan.rels.Freeze(), fps: g.scan.fps.Freeze()}
	g.scanPub.Store(v)
	// The published nodes must never be edited in place again: the writer
	// continues under fresh edit tokens.
	g.scan = scanState{ents: v.ents.Mutable(), rels: v.rels.Mutable(), fps: v.fps.Mutable()}
	g.scanDirty.Store(false)
}

// ScanSnapshot returns the most recently published view without taking g.mu,
// so long listings cannot stall Apply. Before the first publish an empty
// view is returned.
func (g *Graph) ScanSnapshot() *ScanView {
	if !g.scanDirty.Load() {
		if v := g.scanPub.Load(); v != nil {
			return v
		}
	}
	// Publishing is O(1) under the write lock; Apply only marks the view
	// dirty, so its writes edit the writer's nodes in place in between.
	g.mu.Lock()
	if g.scanDirty.Load() || g.scanPub.Load() == nil {
		g.publishScan()
	}
	v := g.scanPub.Load()
	g.mu.Unlock()
	return v
}

// ListEntities mirrors Graph.ListEntities on the snapshot: live entities,
// filtered by typ when non-empty, sorted by ID.
func (v *ScanView) ListEntities(typ string) []model.Entity {
	out := make([]model.Entity, 0, v.ents.Len())
	v.ents.Range(func(_ model.EntityID, e model.Entity) bool {
		if typ != "" && e.Type != typ {
			return true
		}
		out = append(out, e)
		return true
	})

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ListEntitiesByFingerprint mirrors Graph.ListEntitiesByFingerprint on the
// snapshot: it ranges the fingerprint index (one id per fingerprint) and
// takes each entity from the live set, skipping fingerprints whose entity is
// no longer live. Results are sorted by fingerprint.
func (v *ScanView) ListEntitiesByFingerprint(typ string) []model.Entity {
	type keyed struct {
		fp string
		e  model.Entity
	}
	keys := make([]keyed, 0, v.fps.Len())
	v.fps.Range(func(fp string, id model.EntityID) bool {
		e, ok := v.ents.Get(id)
		if !ok {
			return true
		}
		if typ != "" && e.Type != typ {
			return true
		}
		keys = append(keys, keyed{fp: fp, e: e})
		return true
	})

	sort.Slice(keys, func(i, j int) bool { return keys[i].fp < keys[j].fp })

	out := make([]model.Entity, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.e)
	}
	return out
}

// ListRelations mirrors Graph.ListRelations on the snapshot: relations
// filtered by type and/or endpoints (empty arguments match any), sorted by
// ID for stable pagination.
func (v *ScanView) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	out := make([]model.Relation, 0, v.rels.Len())
	v.rels.Range(func(_ model.RelationID, r model.Relation) bool {
		if typ != "" && r.Type != typ {
			return true
		}
		if from != "" && r.From != from {
			return true
		}
		if to != "" && r.To != to {
			return true
		}
		out = append(out, r)
		return true
	})

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Listing returns a consistent snapshot as a groups.Source, so a summary takes
// its entities and relations from the same instant.
func (g *Graph) Listing() groups.Source {
	return g.ScanSnapshot()
}
