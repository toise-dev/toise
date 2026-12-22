// Package netdiff computes the net difference between two instants from the
// event log: it collects the window's events and folds them into lifecycle
// buckets (created, deleted, changed, transient) for entities and relations.
package netdiff

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/store"
)

// Reader is the read-only view of the event log that netdiff needs: a time
// index scan plus per-sequence resolution.
type Reader interface {
	ScanTimeIndex(ctx context.Context, start, end time.Time, newestFirst bool, fn func(store.TimeIndexEntry) error) error
	Resolve(seq uint64) (model.Event, bool, error)
}

// Entry pairs a resolved event with the sequence number of its time index
// entry, so callers can ask for state as of just before the event.
type Entry struct {
	Seq   uint64
	Event model.Event
}

// WalkEntries streams the window oldest-first (the fold is order-sensitive) and
// skips heartbeats from the index tag alone. The fold has always dropped
// heartbeat-only entries as "no net difference"; resolving millions of them
// first was the whole cost of a windowed diff at fleet scale (#351).
func WalkEntries(ctx context.Context, r Reader, from, to time.Time, fn func(Entry) error) error {
	err := r.ScanTimeIndex(ctx, from, to, false, func(e store.TimeIndexEntry) error {
		if e.Tagged && e.ChangeType == model.EntityUnchanged {
			return nil
		}
		ev, ok, rerr := r.Resolve(e.Seq)
		if rerr != nil || !ok {
			return rerr
		}
		if !e.Tagged && ev.Entity != nil && ev.Entity.ChangeType == model.EntityUnchanged {
			return nil
		}
		return fn(Entry{Seq: e.Seq, Event: ev})
	})
	if err != nil {
		return fmt.Errorf("reading changes: %w", err)
	}
	return nil
}

// Walk is WalkEntries for callers that do not need the sequence numbers.
func Walk(ctx context.Context, r Reader, from, to time.Time, fn func(model.Event) error) error {
	return WalkEntries(ctx, r, from, to, func(en Entry) error { return fn(en.Event) })
}

// Collect materializes the window that WalkEntries streams.
func Collect(ctx context.Context, r Reader, from, to time.Time) ([]Entry, error) {
	var entries []Entry
	if err := WalkEntries(ctx, r, from, to, func(en Entry) error {
		entries = append(entries, en)
		return nil
	}); err != nil {
		return nil, err
	}
	return entries, nil
}

// Events returns the plain events of the entries, in order.
func Events(entries []Entry) []model.Event {
	evs := make([]model.Event, 0, len(entries))
	for i := range entries {
		evs = append(evs, entries[i].Event)
	}
	return evs
}

// Filter restricts the fold to one entity type, one relation type, and/or a
// set of entities. An empty field means no filtering on that dimension. When
// Entities is set, entity events are kept only if their entity is in the
// set, relation events only if From or To is in the set; nil means no
// restriction. Filtering applies before bucketing, totals, and the limit, so
// totals count only matching items.
type Filter struct {
	EntityType   string
	RelationType string
	Entities     map[model.EntityID]struct{}
}

// DeletedEntity is an entity that disappeared, with the recorded motive and
// author of its last delete in the window.
type DeletedEntity struct {
	Entity       model.Entity
	DeleteReason string
	DeleteSource model.DeleteSource
}

// ValueChange is one changed attribute of an entity. Key is the public
// spelling of the stored key; a nil Before or After means the key was absent
// on that side. BeforeKnown is false when the state before the change is not
// in the log; in that case Before is nil and says nothing about whether the
// key existed.
type ValueChange struct {
	Key         string
	BeforeKnown bool
	Before      *model.Value
	After       *model.Value
}

// ChangedEntity is an entity present at both instants whose attributes
// changed; ChangedKeys holds the public key spellings, sorted. FirstSeq is
// the smallest sequence number among the entity's events in the window, i.e.
// the earliest-appended one; the "before" state is the one held just before
// it. Values is filled separately by FillValues.
type ChangedEntity struct {
	Entity       model.Entity
	ChangedKeys  []string
	StateChanged bool
	FirstSeq     uint64
	Values       []ValueChange
	storedKeys   []string // changed keys in stored spelling, sorted, for FillValues
}

// Totals counts every bucket before the per-bucket limit.
type Totals struct {
	EntitiesCreated    int
	EntitiesDeleted    int
	EntitiesChanged    int
	EntitiesTransient  int
	RelationsAdded     int
	RelationsRemoved   int
	RelationsChanged   int
	RelationsTransient int
}

// Result is the folded net difference between two instants.
type Result struct {
	EntitiesCreated    []model.Entity
	EntitiesDeleted    []DeletedEntity
	EntitiesChanged    []ChangedEntity
	EntitiesTransient  []DeletedEntity
	RelationsAdded     []model.Relation
	RelationsRemoved   []model.Relation
	RelationsChanged   []model.Relation
	RelationsTransient []model.Relation
	Totals             Totals
	Truncated          bool
}

// entityFold accumulates one entity's events across the window.
type entityFold struct {
	createdFirst  bool             // the first event in the window was entity.created
	lastLifecycle model.ChangeType // last created/deleted seen (0 = none)
	changedKeys   map[string]struct{}
	stateChanged  bool
	ent           model.Entity       // latest payload
	deleteReason  string             // last entity.delete.reason seen (empty if none)
	deleteSource  model.DeleteSource // author of the last delete seen (empty = unknown)
	firstSeq      uint64             // smallest seq among the entity's events in the window, i.e. the earliest-appended one
	seq           int                // arrival order, for stable output
}

// relationFold accumulates one relation's events across the window.
type relationFold struct {
	addedFirst    bool
	lastLifecycle model.ChangeType
	attrChanged   bool
	rel           model.Relation
	seq           int
}

// Fold folds the events of a window into net lifecycle buckets. A limit <= 0
// means no limit; when a bucket is cut, Truncated is set but Totals still
// cover everything.
func Fold(entries []Entry, f Filter, limit int) Result {
	var out Result
	entities := make(map[model.EntityID]*entityFold)
	relations := make(map[model.RelationID]*relationFold)
	for _, entry := range entries {
		ev := entry.Event
		switch {
		case ev.Entity != nil:
			ee := ev.Entity
			if f.EntityType != "" && ee.Entity.Type != model.StoredType(f.EntityType) {
				continue
			}
			if f.Entities != nil {
				if _, inSet := f.Entities[ee.Entity.ID]; !inSet {
					continue
				}
			}
			ef := entities[ee.Entity.ID]
			if ef == nil {
				ef = &entityFold{
					createdFirst: ee.ChangeType == model.EntityCreated,
					changedKeys:  make(map[string]struct{}),
					firstSeq:     entry.Seq,
					seq:          len(entities),
				}
				entities[ee.Entity.ID] = ef
			}
			if entry.Seq < ef.firstSeq {
				ef.firstSeq = entry.Seq
			}
			ef.ent = ee.Entity
			switch ee.ChangeType {
			case model.EntityCreated, model.EntityDeleted:
				ef.lastLifecycle = ee.ChangeType
				if ee.ChangeType == model.EntityDeleted {
					ef.deleteReason = ee.DeleteReason
					ef.deleteSource = ee.DeleteSource
				}
			case model.EntityAttributeUpdated, model.EntityStateChanged:
				for _, k := range ee.ChangedKeys {
					ef.changedKeys[k] = struct{}{}
				}
				if ee.ChangeType == model.EntityStateChanged {
					ef.stateChanged = true
				}
			}
		case ev.Relation != nil:
			re := ev.Relation
			if f.RelationType != "" && re.Relation.Type != f.RelationType {
				continue
			}
			if f.Entities != nil {
				_, fromIn := f.Entities[re.Relation.From]
				_, toIn := f.Entities[re.Relation.To]
				if !fromIn && !toIn {
					continue
				}
			}
			rf := relations[re.Relation.ID]
			if rf == nil {
				rf = &relationFold{
					addedFirst: re.ChangeType == model.RelationAdded,
					seq:        len(relations),
				}
				relations[re.Relation.ID] = rf
			}
			rf.rel = re.Relation
			switch re.ChangeType {
			case model.RelationAdded, model.RelationRemoved:
				rf.lastLifecycle = re.ChangeType
			case model.RelationAttributeChanged:
				rf.attrChanged = true
			}
		}
	}

	type entityBucket struct {
		folds []*entityFold
		total *int
	}
	created := entityBucket{total: &out.Totals.EntitiesCreated}
	deleted := entityBucket{total: &out.Totals.EntitiesDeleted}
	changed := entityBucket{total: &out.Totals.EntitiesChanged}
	transient := entityBucket{total: &out.Totals.EntitiesTransient}
	for _, ef := range entities {
		presentAtEnd := ef.lastLifecycle != model.EntityDeleted
		switch {
		case ef.createdFirst && presentAtEnd:
			created.folds = append(created.folds, ef)
		case ef.createdFirst && !presentAtEnd:
			transient.folds = append(transient.folds, ef)
		case !presentAtEnd:
			deleted.folds = append(deleted.folds, ef)
		case len(ef.changedKeys) > 0:
			changed.folds = append(changed.folds, ef)
			// heartbeat-only folds are dropped: no net difference.
		}
	}
	for _, b := range []*entityBucket{&created, &deleted, &changed, &transient} {
		sort.Slice(b.folds, func(i, j int) bool { return b.folds[i].seq < b.folds[j].seq })
		*b.total = len(b.folds)
		if limit > 0 && len(b.folds) > limit {
			b.folds = b.folds[:limit]
			out.Truncated = true
		}
	}
	for _, ef := range created.folds {
		out.EntitiesCreated = append(out.EntitiesCreated, ef.ent)
	}
	for _, ef := range deleted.folds {
		out.EntitiesDeleted = append(out.EntitiesDeleted, DeletedEntity{Entity: ef.ent, DeleteReason: ef.deleteReason, DeleteSource: ef.deleteSource})
	}
	for _, ef := range transient.folds {
		out.EntitiesTransient = append(out.EntitiesTransient, DeletedEntity{Entity: ef.ent, DeleteReason: ef.deleteReason, DeleteSource: ef.deleteSource})
	}
	for _, ef := range changed.folds {
		stored := make([]string, 0, len(ef.changedKeys))
		for k := range ef.changedKeys {
			stored = append(stored, k)
		}
		sort.Strings(stored)
		keys := make([]string, 0, len(stored))
		for _, k := range stored {
			keys = append(keys, model.PublicKey(ef.ent.Type, k))
		}
		sort.Strings(keys)
		out.EntitiesChanged = append(out.EntitiesChanged, ChangedEntity{
			Entity: ef.ent, ChangedKeys: keys, StateChanged: ef.stateChanged,
			FirstSeq: ef.firstSeq, storedKeys: stored,
		})
	}

	type relationBucket struct {
		folds []*relationFold
		total *int
		dst   *[]model.Relation
	}
	relBuckets := []relationBucket{
		{total: &out.Totals.RelationsAdded, dst: &out.RelationsAdded},
		{total: &out.Totals.RelationsRemoved, dst: &out.RelationsRemoved},
		{total: &out.Totals.RelationsChanged, dst: &out.RelationsChanged},
		{total: &out.Totals.RelationsTransient, dst: &out.RelationsTransient},
	}
	for _, rf := range relations {
		presentAtEnd := rf.lastLifecycle != model.RelationRemoved
		switch {
		case rf.addedFirst && presentAtEnd:
			relBuckets[0].folds = append(relBuckets[0].folds, rf)
		case rf.addedFirst && !presentAtEnd:
			relBuckets[3].folds = append(relBuckets[3].folds, rf)
		case !presentAtEnd:
			relBuckets[1].folds = append(relBuckets[1].folds, rf)
		case rf.attrChanged:
			relBuckets[2].folds = append(relBuckets[2].folds, rf)
		}
	}
	for i := range relBuckets {
		b := &relBuckets[i]
		sort.Slice(b.folds, func(x, y int) bool { return b.folds[x].seq < b.folds[y].seq })
		*b.total = len(b.folds)
		if limit > 0 && len(b.folds) > limit {
			b.folds = b.folds[:limit]
			out.Truncated = true
		}
		for _, rf := range b.folds {
			*b.dst = append(*b.dst, rf.rel)
		}
	}
	return out
}

// BeforeReader resolves an entity's full state as it was just before the
// given sequence number.
type BeforeReader interface {
	EntityBefore(ctx context.Context, id model.EntityID, seq uint64) (model.Entity, bool, error)
}

// FillValues fills the Values field of every changed entity in res, in place,
// by reading each entity's state just before its first event in the window.
// When the earlier state is not in the log (ok false: never observed, pruned
// by retention, or too far back), BeforeKnown is false and Before is nil for
// every key.
func FillValues(ctx context.Context, r BeforeReader, res *Result) error {
	for i := range res.EntitiesChanged {
		item := &res.EntitiesChanged[i]
		before, ok, err := r.EntityBefore(ctx, item.Entity.ID, item.FirstSeq)
		if err != nil {
			return fmt.Errorf("reading state before change of %s: %w", item.Entity.ID, err)
		}
		var prev []model.KeyValue
		if ok {
			prev = before.Attributes
		}
		item.Values = AttributeChanges(item.Entity.Type, prev, item.Entity.Attributes, ok, item.storedKeys)
	}
	return nil
}

// AttributeChanges returns one ValueChange per stored key in storedKeys,
// with values looked up by stored key in each of before and after, sorted by
// public key. The returned pointers reference copies, not the input slices.
// When beforeKnown is false, Before is nil for every key without looking it
// up, and BeforeKnown records that on every entry.
func AttributeChanges(entityType string, before, after []model.KeyValue, beforeKnown bool, storedKeys []string) []ValueChange {
	lookup := func(attrs []model.KeyValue, key string) *model.Value {
		for _, kv := range attrs {
			if kv.Key == key {
				v := kv.Value
				return &v
			}
		}
		return nil
	}
	out := make([]ValueChange, 0, len(storedKeys))
	for _, sk := range storedKeys {
		vc := ValueChange{
			Key:         model.PublicKey(entityType, sk),
			BeforeKnown: beforeKnown,
			After:       lookup(after, sk),
		}
		if beforeKnown {
			vc.Before = lookup(before, sk)
		}
		out = append(out, vc)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Summary renders the totals as a one-line natural-language summary.
func Summary(t Totals) string {
	if t == (Totals{}) {
		return "No net change between the two instants."
	}
	var parts []string
	add := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	add(t.EntitiesCreated, "entities created")
	add(t.EntitiesDeleted, "entities deleted")
	add(t.EntitiesChanged, "entities changed")
	add(t.EntitiesTransient, "entities transient (appeared and disappeared)")
	add(t.RelationsAdded, "relations added")
	add(t.RelationsRemoved, "relations removed")
	add(t.RelationsChanged, "relations changed")
	add(t.RelationsTransient, "relations transient")
	return "Net difference: " + strings.Join(parts, ", ") + "."
}

// HorizonWarning returns the retention caveat for a window that reaches before
// the prune horizon: empty when the horizon is zero or the window lies
// entirely after it.
func HorizonWarning(horizon, from, to time.Time) string {
	h := horizon
	if h.IsZero() || !from.Before(h) {
		return ""
	}
	if !to.After(h) {
		return "EMPTY BY RETENTION, not by absence: the whole window you asked for (" +
			formatTime(from) + " to " + formatTime(to) + ") lies before the retention horizon " +
			formatTime(h) + ". Those events were pruned and cannot be counted. A zero here is NOT evidence that nothing happened."
	}
	return "PARTIAL BY RETENTION: your window starts at " + formatTime(from) +
		", before the retention horizon " + formatTime(h) +
		". Events older than the horizon were pruned, so this answer can only cover " +
		formatTime(h) + " to " + formatTime(to) + ". Counts below are for that shorter period, not for the window you asked for."
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
