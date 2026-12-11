package projection

import (
	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
)

var _ groups.Streamer = (*ScanView)(nil)

// RangeEntities walks the snapshot's entities in place; no copy of the graph
// is made, so summaries of very large graphs stay affordable.
func (v *ScanView) RangeEntities(fn func(model.Entity) bool) {
	v.ents.Range(func(_ model.EntityID, e model.Entity) bool {
		return fn(e)
	})
}

func (v *ScanView) RangeRelations(fn func(model.Relation) bool) {
	v.rels.Range(func(_ model.RelationID, r model.Relation) bool {
		return fn(r)
	})
}

func (v *ScanView) Entity(id model.EntityID) (model.Entity, bool) {
	return v.ents.Get(id)
}

// StreamSizes reports the view's entity and relation counts as size hints.
func (v *ScanView) StreamSizes() (entities, relations int) {
	return v.ents.Len(), v.rels.Len()
}

// UniqueEntityIDs reports that RangeEntities yields each id once: the
// snapshot is keyed by id.
func (v *ScanView) UniqueEntityIDs() bool { return true }

// EntityParts, RangeEntityPart and EntityPartOf split the snapshot's
// entities into disjoint parts that may be walked from several goroutines
// at once; walking parts 0..EntityParts()-1 in order is RangeEntities.
func (v *ScanView) EntityParts() int { return v.ents.NumParts() }

func (v *ScanView) RangeEntityPart(p int, fn func(model.Entity) bool) {
	v.ents.RangePart(p, func(_ model.EntityID, e model.Entity) bool { return fn(e) })
}

func (v *ScanView) EntityPartOf(id model.EntityID) int { return v.ents.PartOf(id) }

// RelationParts and RangeRelationPart do the same for relations.
func (v *ScanView) RelationParts() int { return v.rels.NumParts() }

func (v *ScanView) RangeRelationPart(p int, fn func(model.Relation) bool) {
	v.rels.RangePart(p, func(_ model.RelationID, r model.Relation) bool { return fn(r) })
}
