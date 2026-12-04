// Package traverse holds the graph walks that more than one read surface
// answers from, so each surface derives them the same way.
package traverse

import (
	"github.com/toise-dev/toise/internal/model"
)

// Graph is the read access the traversals need.
type Graph interface {
	GetEntity(id model.EntityID) (model.Entity, bool, bool)
	ListEntities(typ string) []model.Entity
	ListRelations(typ string, from, to model.EntityID) []model.Relation
	RelationsTouching(id model.EntityID, relType string) []model.Relation
}

// Edge is one traversable step from an entity, in either direction.
type Edge struct {
	Rel       model.Relation
	Other     model.EntityID
	Direction string // "outgoing" when the edge leaves the current entity
}

// EdgesOf lists the traversable edges of id on g, deterministically ordered,
// with deleted endpoints already excluded. Taking the graph as a parameter
// lets every traversal run against an as-of fold as well as the live
// projection (#135).
func EdgesOf(g Graph, id model.EntityID, relType string) []Edge {
	// One indexed lookup over id's incident edges (sorted by rel id) instead of
	// two full ListRelations scans of every relation in the graph.
	rels := g.RelationsTouching(id, relType)
	out := make([]Edge, 0, len(rels))
	for i := range rels {
		r := rels[i]
		other, direction := r.To, "outgoing"
		if r.To == id && r.From != id { // incoming; a self-loop stays outgoing
			other, direction = r.From, "incoming"
		}
		if _, ok, deleted := g.GetEntity(other); !ok || deleted {
			continue
		}
		out = append(out, Edge{Rel: r, Other: other, Direction: direction})
	}
	return out
}
