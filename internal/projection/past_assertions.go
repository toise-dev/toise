package projection

import (
	"fmt"
	"slices"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// PastAssertionWindow bounds how recent a producer's last word on a thing must
// be for an as-of read to name it. An as-of read names the producers whose
// latest event about a thing falls within this window before the instant; a
// producer that releases a thing without a deletion writes no event, so the
// log can only say who spoke recently, and the window states how recently.
const PastAssertionWindow = 15 * time.Minute

// speaker identifies who wrote an event and how it was collected.
type speaker struct {
	producer string
	scope    string
}

// pastAssertions tracks the latest event time per producer for each entity
// and relation. The zero value (nil maps) means disabled: every method is a
// no-op when entities is nil.
type pastAssertions struct {
	entities  map[model.EntityID]map[speaker]time.Time
	relations map[model.RelationID]map[speaker]time.Time
}

// enable allocates the tracking maps, turning tracking on.
func (p *pastAssertions) enable() {
	p.entities = make(map[model.EntityID]map[speaker]time.Time)
	p.relations = make(map[model.RelationID]map[speaker]time.Time)
}

// observeEntity records the speaker of an entity event. Deletions forget the
// entity entirely.
func (p *pastAssertions) observeEntity(ee *model.EntityEvent) {
	if p.entities == nil {
		return
	}
	id := ee.Entity.ID
	if ee.ChangeType == model.EntityDeleted {
		delete(p.entities, id)
		return
	}
	m, ok := p.entities[id]
	if !ok {
		m = make(map[speaker]time.Time)
		p.entities[id] = m
	}
	s := speaker{ee.Producer, ee.Scope}
	if prev, ok := m[s]; !ok || ee.EventTime.After(prev) {
		m[s] = ee.EventTime
	}
}

// observeRelation records the speaker of a relation event. Removals forget
// the relation entirely.
func (p *pastAssertions) observeRelation(re *model.RelationEvent) {
	if p.entities == nil {
		return
	}
	id := re.Relation.ID
	if re.ChangeType == model.RelationRemoved {
		delete(p.relations, id)
		return
	}
	m, ok := p.relations[id]
	if !ok {
		m = make(map[speaker]time.Time)
		p.relations[id] = m
	}
	s := speaker{re.Producer, re.Scope}
	if prev, ok := m[s]; !ok || re.EventTime.After(prev) {
		m[s] = re.EventTime
	}
}

// PastAssertion names the producers that recently asserted a thing.
// Producers and Scopes are sorted and deduplicated, from speakers with a
// non-empty producer; Unattributed counts speakers with an empty producer in
// the window (events written before the producer field existed, or sent with
// no identity).
type PastAssertion struct {
	Producers    []string
	Scopes       []string
	Unattributed int
}

// collect gathers the speakers in m whose latest event time t is not after
// at and within PastAssertionWindow of it.
func collect(m map[speaker]time.Time, at time.Time) PastAssertion {
	var pa PastAssertion
	for s, t := range m {
		if t.After(at) || at.Sub(t) > PastAssertionWindow {
			continue
		}
		if s.producer == "" {
			pa.Unattributed++
			continue
		}
		pa.Producers = append(pa.Producers, s.producer)
		if s.scope != "" {
			pa.Scopes = append(pa.Scopes, s.scope)
		}
	}
	slices.Sort(pa.Producers)
	pa.Producers = slices.Compact(pa.Producers)
	slices.Sort(pa.Scopes)
	pa.Scopes = slices.Compact(pa.Scopes)
	return pa
}

// PastAssertingProducers reports which producers recently asserted the
// entity before the instant at. The boolean is false when tracking is
// disabled: only a graph folded for an as-of read tracks this; the live
// graph answers from the engine's references instead.
func (g *Graph) PastAssertingProducers(id model.EntityID, at time.Time) (PastAssertion, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.past.entities == nil {
		return PastAssertion{}, false
	}
	return collect(g.past.entities[id], at), true
}

// PastRelationAssertingProducers reports which producers recently asserted
// the relation before the instant at. The boolean is false when tracking is
// disabled: only a graph folded for an as-of read tracks this; the live
// graph answers from the engine's references instead.
func (g *Graph) PastRelationAssertingProducers(id model.RelationID, at time.Time) (PastAssertion, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.past.entities == nil {
		return PastAssertion{}, false
	}
	return collect(g.past.relations[id], at), true
}

// PastProvenance keeps the MCP and GraphQL wordings identical.
func PastProvenance(names string, unattributed int) string {
	s := "this answer reads a PAST instant: " + names + " name the producers whose latest event about this entity falls within the " +
		fmt.Sprintf("%d", int(PastAssertionWindow.Minutes())) +
		" minutes before that instant, read from the event log. A producer that stopped asserting it without a deletion is still named until its last event is older than that; one that reports less often than every 15 minutes may be missing. Cadence stays withheld."
	if unattributed > 0 {
		noun := "speaker"
		if unattributed != 1 {
			noun = "speakers"
		}
		s += " " + fmt.Sprintf("%d %s", unattributed, noun) +
			" in that window wrote events that carry no producer (written before Toise recorded it, or sent with no identity), so the list may be incomplete."
	}
	return s
}
