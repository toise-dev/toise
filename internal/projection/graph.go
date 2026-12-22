package projection

import (
	"cmp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// EventScanner replays events in append order. The store satisfies it.
type EventScanner interface {
	Scan(fn func(seq uint64, ev model.Event) error) error
}

// defaultTombstoneCap bounds how many soft-deleted entities keep their full
// payload readable by id. Beyond it the oldest tombstones are evicted from the
// projection entirely — their history stays in the log (entity_history), but
// GetEntity answers not-found. Without a bound, projection memory grows with
// CUMULATIVE churn (every veth interface that ever flapped), not with the
// live graph (#140).
const defaultTombstoneCap = 1024

// defaultTombstoneTTL is the grace window during which a soft-deleted entity's
// identity stays resurrectable: a producer that goes silent (crash, partition,
// a heartbeat slower than its interval) and returns within it keeps its original
// logical id and a continuous history, instead of being minted a fresh ULID
// (#183). The cap still bounds memory; the TTL bounds how stale a resurrection
// may be.
const defaultTombstoneTTL = 15 * time.Minute

// Graph is the in-memory projection of the event log. It is safe for concurrent
// use.
type Graph struct {
	mu sync.RWMutex

	// deleted may mark ids that have no stored body at all (their create aged
	// out of retention); that quirk is load-bearing for tombstone accounting.
	deleted map[model.EntityID]bool
	// dead holds the stored body of a soft-deleted entity; a live body lives
	// only in st.ents. An id is in st.ents iff it has a body and is not
	// deleted, in dead iff it has a body and is deleted.
	dead map[model.EntityID]model.Entity

	// hosts is the host history the log describes, for host name claims.
	hosts *hostHistory
	// past is enabled only on a graph folded for an as-of read.
	past pastAssertions
	// speech tracks which producers spoke for themselves, for the clone check.
	speech producerSpeech

	out map[model.EntityID]map[model.RelationID]struct{}
	in  map[model.EntityID]map[model.RelationID]struct{}

	// fpOthers holds, per fingerprint, the other live ids carrying it besides
	// the indexed owner (st.fps), so one can take over when the indexed owner
	// leaves.
	fpOthers map[string]map[model.EntityID]struct{}
	byType   map[string]map[model.EntityID]struct{}

	resolve resolveIndex
	gc      groupCounters

	st        store
	scanPub   atomic.Pointer[ScanView]
	scanDirty atomic.Bool

	// tombstones is the deletion-order queue backing the bounded tombstone
	// cache; tombstoneCap bounds liveTombstones, the count of queue entries
	// still actually tombstoned (the queue may carry stale ids) (#140).
	tombstones     []model.EntityID
	tombstoneCap   int
	liveTombstones int

	// tombByHash keeps the identity->id mapping of soft-deleted entities so a
	// re-asserted identity resurrects its original logical id (#183). It mirrors
	// the fingerprint index but for tombstones; an id leaves it on resurrection
	// or eviction.
	tombByHash map[string]model.EntityID
	// tombDeadline is when each tombstone leaves the resurrection grace window.
	tombDeadline map[model.EntityID]time.Time
	tombstoneTTL time.Duration
	now          func() time.Time
}

// New returns an empty graph with the default tombstone bound.
func New() *Graph {
	return NewWithTombstoneCap(defaultTombstoneCap)
}

// NewWithTombstoneCap returns an empty graph keeping at most limit soft-deleted
// entities readable by id (limit <= 0 means the default).
func NewWithTombstoneCap(limit int) *Graph {
	if limit <= 0 {
		limit = defaultTombstoneCap
	}
	g := &Graph{
		deleted:      make(map[model.EntityID]bool),
		dead:         make(map[model.EntityID]model.Entity),
		out:          make(map[model.EntityID]map[model.RelationID]struct{}),
		in:           make(map[model.EntityID]map[model.RelationID]struct{}),
		fpOthers:     make(map[string]map[model.EntityID]struct{}),
		byType:       make(map[string]map[model.EntityID]struct{}),
		resolve:      newResolveIndex(),
		gc:           newGroupCounters(),
		hosts:        newHostHistory(),
		speech:       newProducerSpeech(),
		tombstoneCap: limit,
		tombByHash:   make(map[string]model.EntityID),
		tombDeadline: make(map[model.EntityID]time.Time),
		tombstoneTTL: defaultTombstoneTTL,
		now:          time.Now,
	}
	g.publishScan()
	return g
}

// stored returns the entity body whether live or soft-deleted — the
// equivalent of a lookup in the old single entities map. The caller must hold
// g.mu.
func (g *Graph) stored(id model.EntityID) (model.Entity, bool) {
	if e, ok := g.liveEntity(id); ok {
		return e, true
	}
	e, ok := g.dead[id]
	return e, ok
}

func (g *Graph) liveEntity(id model.EntityID) (model.Entity, bool) {
	return g.st.ents.Get(id)
}

func (g *Graph) relation(id model.RelationID) (model.Relation, bool) {
	return g.st.rels.Get(id)
}

func (g *Graph) fingerprintOwner(fp string) (model.EntityID, bool) {
	return g.st.fps.Get(fp)
}

func (g *Graph) storedCount() int {
	return g.st.ents.Len() + len(g.dead)
}

// SetClock overrides the clock backing the tombstone grace window (for tests
// and for sharing the engine's clock). A nil clock is ignored.
func (g *Graph) SetClock(now func() time.Time) {
	if now == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.now = now
}

// SetTombstoneTTL overrides the resurrection grace window. A non-positive ttl
// disables the time bound (tombstones are then retained until the cap evicts
// them).
func (g *Graph) SetTombstoneTTL(ttl time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tombstoneTTL = ttl
}

// TombstoneTTL returns the resurrection grace window in force — the observable
// half of SetTombstoneTTL, so wiring (config → registry → every stack) can be
// verified rather than trusted.
func (g *Graph) TombstoneTTL() time.Duration {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.tombstoneTTL
}

// TombstoneCap returns the per-tenant bound on soft-deleted entities kept for
// resurrection that was applied when this graph was opened.
func (g *Graph) TombstoneCap() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.tombstoneCap
}

// Replay rebuilds the graph by applying every event from the scanner in order.
func (g *Graph) Replay(s EventScanner) error {
	return s.Scan(func(_ uint64, ev model.Event) error {
		g.Apply(ev)
		return nil
	})
}

// Apply mutates the graph for a single qualified event.
func (g *Graph) Apply(ev model.Event) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case ev.Entity != nil:
		g.applyEntity(ev.Entity)
	case ev.Relation != nil:
		g.applyRelation(ev.Relation)
	}
	g.scanDirty.Store(true)
}

func (g *Graph) applyEntity(ee *model.EntityEvent) {
	g.speech.observeEntity(ee)
	id := ee.Entity.ID
	body := ee.Entity
	if ee.ChangeType == model.EntityDeleted {
		// A delete may carry no body; the stored one still names the host.
		if e, ok := g.stored(id); ok {
			body = e
		}
	}
	g.hosts.observe(ee.ChangeType, body, ee.RecordedAt)
	g.past.observeEntity(ee)
	switch ee.ChangeType {
	case model.EntityCreated:
		g.putEntity(ee.Entity)
	case model.EntityIdentityChanged:
		if old, ok := g.stored(id); ok {
			g.fpDetach(old.IdentityHash(), id)
		}
		g.putEntity(ee.Entity)
	case model.EntityAttributeUpdated, model.EntityStateChanged:
		// Identity is unchanged, but route through putEntity anyway (it is
		// idempotent): after retention pruning this can be the entity's first
		// surviving event on replay, and skipping the fingerprint/byType
		// indexes here would leave the entity unmatchable — the next
		// observation would mint a permanent duplicate (#107).
		g.putEntity(ee.Entity)
	case model.EntityDeleted:
		var gone model.Entity
		wasLive := false
		if e, ok := g.stored(id); ok {
			// Retain the identity->id mapping as a tombstone so a re-asserted
			// identity resurrects this id rather than minting a new one (#183).
			h := e.IdentityHash()
			g.fpDetach(h, id)
			g.tombByHash[h] = id
			if set := g.byType[e.Type]; set != nil {
				delete(set, id)
			}
			if !g.deleted[id] {
				g.resolve.remove(e)
				gone, wasLive = e, true
			}
		}
		// Only a live body becomes a tombstone. An id with no stored body (never
		// seen, or its create aged out of retention) would take a slot under the
		// cap and be written to snapshots as an empty entity (#709).
		if wasLive {
			g.deleted[id] = true
			// The body moves out of the live store so snapshots stop listing it,
			// but stays readable by id until eviction.
			g.dead[id] = gone
			g.st.ents = g.st.ents.Delete(id)
			g.gc.entityDeleted(g, gone)
			g.tombstones = append(g.tombstones, id)
			g.liveTombstones++
			if g.tombstoneTTL > 0 {
				// Anchor the grace window on the deletion event's recorded time,
				// not the apply-time clock: replay on restart re-applies the
				// event tail before the engine's clock is wired (registry
				// openStack replays, then change.New calls SetClock), so g.now()
				// would be boot time and revive the window for entities deleted
				// long before the restart. RecordedAt is absolute and survives
				// replay/snapshot; a window that elapsed during downtime then
				// arrives already expired.
				base := ee.RecordedAt
				if base.IsZero() && g.now != nil {
					base = g.now()
				}
				if !base.IsZero() {
					g.tombDeadline[id] = base.Add(g.tombstoneTTL)
				}
			}
			g.evictTombstones()
		}
	case model.EntityUnchanged:
		// heartbeat: ensure presence, no state change
		if _, ok := g.stored(id); !ok {
			g.putEntity(ee.Entity)
		}
	}
}

// evictTombstones drops the oldest soft-deleted entities beyond the cap,
// amortized O(1) per delete. Entries whose entity was resurrected (replay
// ensure-presence) are skipped — the queue may carry stale ids, the maps and
// the live counter are the truth.
func (g *Graph) evictTombstones() {
	for g.liveTombstones > g.tombstoneCap && len(g.tombstones) > 0 {
		id := g.tombstones[0]
		g.tombstones = g.tombstones[1:]
		if !g.deleted[id] {
			continue // stale entry; not a tombstone anymore
		}
		g.dropTombstone(id)
	}
}

// dropTombstone evicts one soft-deleted entity entirely: it stops being
// readable by id and is no longer resurrectable by identity. The caller must
// hold the write lock and have confirmed g.deleted[id].
func (g *Graph) dropTombstone(id model.EntityID) {
	if e, ok := g.dead[id]; ok {
		h := e.IdentityHash()
		if g.tombByHash[h] == id { // a newer incarnation may already own the hash
			delete(g.tombByHash, h)
		}
	}
	delete(g.dead, id)
	delete(g.deleted, id)
	delete(g.tombDeadline, id)
	g.liveTombstones--
}

// PruneTombstones drops soft-deleted entities whose grace window has elapsed,
// so the resurrection window is bounded in time, not only in count. Returns the
// number pruned. Drive it from the same ticker as the engine's Sweep.
func (g *Graph) PruneTombstones() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.now == nil || g.tombstoneTTL <= 0 {
		return 0
	}
	now := g.now()
	n := 0
	for id, deadline := range g.tombDeadline {
		if !now.After(deadline) {
			continue
		}
		if g.deleted[id] {
			g.dropTombstone(id) // leaves a stale entry in the tombstones queue; evict skips it
			n++
			continue
		}
		delete(g.tombDeadline, id) // resurrected since; deadline is moot
	}
	// The cap path (evictTombstones) is the only consumer that pops the queue,
	// and under the default TTL window liveTombstones stays far below the cap, so
	// the queue is never compacted there. Drop the stale entries left by TTL
	// pruning and resurrection here, otherwise the backing slice grows without
	// bound under steady delete churn — the cumulative growth #140 bounds for
	// the cache must hold for the queue too.
	if len(g.tombstones) > 2*g.liveTombstones {
		g.compactTombstones()
	}
	return n
}

// compactTombstones rewrites the deletion-order queue in place, keeping only ids
// still soft-deleted (one entry each, oldest position wins). The caller must hold
// the write lock.
func (g *Graph) compactTombstones() {
	kept := g.tombstones[:0]
	seen := make(map[model.EntityID]struct{}, g.liveTombstones)
	for _, id := range g.tombstones {
		if !g.deleted[id] {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		kept = append(kept, id)
	}
	g.tombstones = kept
}

func (g *Graph) putEntity(e model.Entity) {
	prev, hadBody := g.stored(e.ID)
	hadOld := hadBody && !g.deleted[e.ID]
	if hadOld {
		g.resolve.remove(prev)
		if prev.Type != e.Type {
			delete(g.byType[prev.Type], e.ID)
		}
	}
	if hadBody {
		// Identity can drift without an explicit EntityIdentityChanged event
		// (replay pruning, #107), so unhook the previous fingerprint here too.
		// fpDetach hands ownership to another live holder of that fingerprint
		// if there is one, so the mapping never silently disappears.
		if oh := prev.IdentityHash(); oh != e.IdentityHash() {
			g.fpDetach(oh, e.ID)
		}
	}
	g.resolve.add(e)
	g.st.ents = g.st.ents.Set(e.ID, e)
	h := e.IdentityHash()
	if g.deleted[e.ID] {
		g.liveTombstones-- // resurrection un-tombstones; its queue entry goes stale
		delete(g.tombDeadline, e.ID)
	}
	delete(g.deleted, e.ID)
	delete(g.dead, e.ID)    // the body is live again; it lives only in st.ents now
	delete(g.tombByHash, h) // identity is live again (or owned by this id now)
	g.fpAttach(h, e.ID)
	set := g.byType[e.Type]
	if set == nil {
		set = make(map[model.EntityID]struct{})
		g.byType[e.Type] = set
	}
	set[e.ID] = struct{}{}
	g.gc.entityPut(g, prev, hadOld, e)
}

func (g *Graph) applyRelation(re *model.RelationEvent) {
	g.speech.observeRelation(re)
	g.past.observeRelation(re)
	r := re.Relation
	switch re.ChangeType {
	case model.RelationAdded:
		_, existed := g.relation(r.ID)
		g.st.rels = g.st.rels.Set(r.ID, r)
		g.addAdjacency(r)
		if !existed {
			g.gc.relationAdded(g, r)
		}
	case model.RelationAttributeChanged:
		// Same replay-after-pruning shape as for entities: this can be the
		// relation's first surviving event, so (re-)index the adjacency too;
		// addAdjacency is idempotent (#107).
		_, existed := g.relation(r.ID)
		g.st.rels = g.st.rels.Set(r.ID, r)
		g.addAdjacency(r)
		if !existed {
			g.gc.relationAdded(g, r)
		}
	case model.RelationRemoved:
		old, existed := g.relation(r.ID)
		g.st.rels = g.st.rels.Delete(r.ID)
		if s := g.out[r.From]; s != nil {
			delete(s, r.ID)
		}
		if s := g.in[r.To]; s != nil {
			delete(s, r.ID)
		}
		if existed {
			g.gc.relationRemoved(g, old)
		}
	}
}

func (g *Graph) addAdjacency(r model.Relation) {
	if g.out[r.From] == nil {
		g.out[r.From] = make(map[model.RelationID]struct{})
	}
	g.out[r.From][r.ID] = struct{}{}
	if g.in[r.To] == nil {
		g.in[r.To] = make(map[model.RelationID]struct{})
	}
	g.in[r.To][r.ID] = struct{}{}
}

// GetEntity returns the entity, whether it exists, and whether it is soft-deleted.
func (g *Graph) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	e, ok := g.stored(id)
	return e, ok, g.deleted[id]
}

// GetRelation returns the relation if present.
func (g *Graph) GetRelation(id model.RelationID) (model.Relation, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.relation(id)
}

// EntityCount returns the number of live (non-deleted) entities. The live
// store holds exactly the live entities — a soft delete moves the body out of
// it — so its size is the count directly.
func (g *Graph) EntityCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.st.ents.Len()
}

// RelationCount returns the number of relations.
func (g *Graph) RelationCount() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.st.rels.Len()
}

// CountByType returns the count of live entities per type.
func (g *Graph) CountByType() map[string]int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make(map[string]int)
	for t, set := range g.byType {
		n := 0
		for id := range set {
			if !g.deleted[id] {
				n++
			}
		}
		if n > 0 {
			out[t] = n
		}
	}
	return out
}

// Neighbors returns the live entities reachable from id by traversing relations
// (in either direction) up to depth hops. relType filters by relation type when
// non-empty. The starting entity is not included.
func (g *Graph) Neighbors(id model.EntityID, relType string, depth int) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if depth < 1 {
		return nil
	}
	visited := map[model.EntityID]struct{}{id: {}}
	frontier := []model.EntityID{id}
	var result []model.Entity
	for d := 0; d < depth && len(frontier) > 0; d++ {
		var next []model.EntityID
		for _, cur := range frontier {
			for rid := range g.out[cur] {
				if r, ok := g.relation(rid); ok {
					g.visitNeighbor(r.To, relType, r.Type, visited, &next, &result)
				}
			}
			for rid := range g.in[cur] {
				if r, ok := g.relation(rid); ok {
					g.visitNeighbor(r.From, relType, r.Type, visited, &next, &result)
				}
			}
		}
		frontier = next
	}
	return result
}

func (g *Graph) visitNeighbor(nb model.EntityID, relType, edgeType string, visited map[model.EntityID]struct{}, next *[]model.EntityID, result *[]model.Entity) {
	if relType != "" && edgeType != relType {
		return
	}
	if _, seen := visited[nb]; seen {
		return
	}
	visited[nb] = struct{}{}
	*next = append(*next, nb)
	if e, ok := g.liveEntity(nb); ok {
		*result = append(*result, e)
	}
}

// ListEntities returns the live (non-deleted) entities, optionally filtered by
// type, sorted by logical id for stable pagination.
// ListEntitiesByFingerprint returns live entities of a type ordered by their
// identity fingerprint, which is the only ordering a paged read can resume
// against: every replica computes the same fingerprint, and it does not move
// when an entity is re-minted after a silence, where the local id does both.
//
// It reads the fingerprints from the fingerprint index instead of recomputing them.
// Hashing every candidate to order a page of fifty cost 11k allocations where
// 1k sufficed, and hashing inside a sort comparator cost 278k — the comparator
// runs O(n log n) times. The index already holds the answer.
// PageEntitiesByFingerprint returns one fingerprint-ordered page and the
// fingerprint to resume after, empty when the page is the last.
//
// It resolves ONLY the page. Returning every candidate so a caller could slice
// fifty of them copied ten thousand entity structs per call, which the bench
// gate measured as a 24-to-40% slowdown — under the threshold on a quiet runner
// and over it on a noisy one, which is the worst place for a number to sit.
//
// Ordering keys are read from the fingerprint index, never recomputed: hashing
// every candidate cost 11k allocations where 1k sufficed, and hashing inside a
// sort comparator cost 278k, because a comparator runs O(n log n) times.
// total counts the WHOLE matching set, independent of the cursor: a page that
// reported its own size as the total would be the lying answer this surface
// exists to remove.
// boundedTop keeps the limit smallest keys seen so far in a max-heap: the root
// is the largest of the kept set and is replaced whenever a smaller key arrives.
type boundedTop[T cmp.Ordered] struct {
	items []T
	limit int
}

func newBoundedTop[T cmp.Ordered](limit int) *boundedTop[T] {
	return &boundedTop[T]{limit: limit}
}

func (t *boundedTop[T]) offer(x T) {
	if t.limit <= 0 {
		return
	}
	if len(t.items) < t.limit {
		t.items = append(t.items, x)
		t.siftUp(len(t.items) - 1)
		return
	}
	if x < t.items[0] {
		t.items[0] = x
		t.siftDown(0)
	}
}

func (t *boundedTop[T]) sorted() []T {
	out := make([]T, len(t.items))
	copy(out, t.items)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (t *boundedTop[T]) siftUp(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if t.items[parent] >= t.items[i] {
			break
		}
		t.items[parent], t.items[i] = t.items[i], t.items[parent]
		i = parent
	}
}

func (t *boundedTop[T]) siftDown(i int) {
	n := len(t.items)
	for {
		left := 2*i + 1
		right := 2*i + 2
		largest := i
		if left < n && t.items[left] > t.items[largest] {
			largest = left
		}
		if right < n && t.items[right] > t.items[largest] {
			largest = right
		}
		if largest == i {
			break
		}
		t.items[i], t.items[largest] = t.items[largest], t.items[i]
		i = largest
	}
}

func (g *Graph) PageEntitiesByFingerprint(typ, after string, limit int) (page []model.Entity, next string, total int) {
	return g.PageEntitiesExcept(typ, nil, after, limit)
}

// PageEntitiesExcept applies the exclusion before paging, in the same locked
// pass, so total, next and the page itself all describe the filtered set.
func (g *Graph) PageEntitiesExcept(typ string, exclude map[string]struct{}, after string, limit int) (page []model.Entity, next string, total int) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	var byType map[model.EntityID]struct{}
	filterByType := typ != ""
	if filterByType {
		if _, skipped := exclude[typ]; skipped {
			return make([]model.Entity, 0), "", 0
		}
		byType = g.byType[typ]
	}

	var excludedMaps []map[model.EntityID]struct{}
	if !filterByType {
		for t := range exclude {
			if m := g.byType[t]; m != nil {
				excludedMaps = append(excludedMaps, m)
			}
		}
	}

	top := newBoundedTop[string](limit)
	seen := 0
	g.st.fps.Range(func(fp string, id model.EntityID) bool {
		if g.deleted[id] {
			return true
		}
		if filterByType {
			if _, ok := byType[id]; !ok {
				return true
			}
		} else {
			for _, m := range excludedMaps {
				if _, skipped := m[id]; skipped {
					return true
				}
			}
		}
		total++
		if after != "" && fp <= after {
			return true
		}
		seen++
		if limit > 0 {
			top.offer(fp)
		}
		return true
	})

	keys := top.sorted()

	page = make([]model.Entity, 0, len(keys))
	for _, fp := range keys {
		if id, ok := g.fingerprintOwner(fp); ok {
			if e, ok := g.liveEntity(id); ok {
				page = append(page, e)
			}
		}
	}
	if seen > limit && limit > 0 {
		next = keys[len(keys)-1]
	}
	return page, next, total
}

func (g *Graph) PageRelations(typ string, from, to model.EntityID, after string, limit int) (page []model.Relation, next string, total int) {
	return g.PageRelationsExcept(typ, from, to, nil, after, limit)
}

// PageRelationsExcept leaves out relations with either end of an excluded
// type, before paging, so total and next describe the filtered set. An end
// unknown to the graph has no type and never excludes.
func (g *Graph) PageRelationsExcept(typ string, from, to model.EntityID, excludeEndpointTypes map[string]struct{}, after string, limit int) (page []model.Relation, next string, total int) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	excludedEnd := func(id model.EntityID) bool {
		e, ok := g.stored(id)
		if !ok {
			return false
		}
		_, hit := excludeEndpointTypes[e.Type]
		return hit
	}
	match := func(r model.Relation) bool {
		if typ != "" && r.Type != typ {
			return false
		}
		if from != "" && r.From != from {
			return false
		}
		if to != "" && r.To != to {
			return false
		}
		if len(excludeEndpointTypes) > 0 && (excludedEnd(r.From) || excludedEnd(r.To)) {
			return false
		}
		return true
	}

	top := newBoundedTop[string](limit)
	seen := 0

	offer := func(rid model.RelationID) {
		if after != "" && string(rid) <= after {
			return
		}
		seen++
		if limit > 0 {
			top.offer(string(rid))
		}
	}

	if from != "" || to != "" {
		var ids map[model.RelationID]struct{}
		// Choose the smaller adjacency set when both ends are known: the other
		// end is filtered later anyway.
		switch {
		case from != "" && to != "" && len(g.out[from]) <= len(g.in[to]):
			ids = g.out[from]
		case from != "" && to != "":
			ids = g.in[to]
		case from != "":
			ids = g.out[from]
		default:
			ids = g.in[to]
		}
		for rid := range ids {
			r, ok := g.relation(rid)
			if !ok || !match(r) {
				continue
			}
			total++
			offer(rid)
		}
	} else {
		g.st.rels.Range(func(rid model.RelationID, r model.Relation) bool {
			if !match(r) {
				return true
			}
			total++
			offer(rid)
			return true
		})
	}

	keys := top.sorted()

	page = make([]model.Relation, 0, len(keys))
	for _, key := range keys {
		if r, ok := g.relation(model.RelationID(key)); ok {
			page = append(page, r)
		}
	}
	if seen > limit && limit > 0 {
		next = keys[len(keys)-1]
	}
	return page, next, total
}

// ListEntitiesByFingerprint, ListEntities and ListRelations read the published
// snapshot without taking g.mu, so a full listing never stalls Apply.
func (g *Graph) ListEntitiesByFingerprint(typ string) []model.Entity {
	return g.ScanSnapshot().ListEntitiesByFingerprint(typ)
}

func (g *Graph) ListEntities(typ string) []model.Entity {
	return g.ScanSnapshot().ListEntities(typ)
}

// ListRelations returns relations filtered by type and/or endpoints (empty
// arguments match any), sorted by id for stable pagination.
func (g *Graph) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	return g.ScanSnapshot().ListRelations(typ, from, to)
}

// RelationsTouching returns every relation incident to id (as From or To),
// optionally filtered by type, using the out/in adjacency index — O(degree of id)
// rather than the full O(all relations) scan two ListRelations calls would do.
// Order is by relation id, like ListRelations; a self-loop appears once.
func (g *Graph) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	g.mu.RLock()
	defer g.mu.RUnlock()
	seen := make(map[model.RelationID]struct{})
	var out []model.Relation
	add := func(rid model.RelationID) {
		if _, dup := seen[rid]; dup {
			return
		}
		r, ok := g.relation(rid)
		if !ok || (relType != "" && r.Type != relType) {
			return
		}
		seen[rid] = struct{}{}
		out = append(out, r)
	}
	for rid := range g.out[id] {
		add(rid)
	}
	for rid := range g.in[id] {
		add(rid)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// MatchIdentity finds the logical entity ID for an observed identity by an
// exact identity-hash match against a live entity of the same type. Identity is
// immutable (ADR 0018, superseding ADR 0017): an observation whose identity does
// not match exactly is a different entity, never a tolerant/fuzzy match.
func (g *Graph) MatchIdentity(typ string, identity []model.KeyValue) (model.EntityID, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	hash := model.Entity{Type: typ, Identity: identity}.IdentityHash()
	if id, ok := g.fingerprintOwner(hash); ok && !g.deleted[id] {
		return id, true
	}
	return "", false
}

// MatchTombstone finds the logical id of a soft-deleted entity whose identity
// matches exactly and whose resurrection grace window has not elapsed (#183).
// The engine uses it, after MatchIdentity misses, to resurrect an entity's
// original id instead of minting a new one — keeping entity_history continuous
// across a producer outage. Identity matching is exact, as for live entities.
func (g *Graph) MatchTombstone(typ string, identity []model.KeyValue) (model.EntityID, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	hash := model.Entity{Type: typ, Identity: identity}.IdentityHash()
	id, ok := g.tombByHash[hash]
	if !ok || !g.deleted[id] {
		return "", false
	}
	if g.now != nil && g.tombstoneTTL > 0 {
		if deadline, ok := g.tombDeadline[id]; ok && g.now().After(deadline) {
			return "", false // past the grace window: treat as genuinely gone
		}
	}
	return id, true
}

// ResolveFingerprint finds the logical entity id an identity fingerprint names
// (ADR 0035). The fingerprint is Entity.IdentityHash(): deterministic, so every
// node computes the same value for the same entity without coordinating, where
// a logical id is node-local and incarnation-scoped.
//
// Soft-deleted entities resolve too, so a fingerprint reaches exactly what its
// logical id reaches — a tombstone stays readable by id until it is pruned, and
// a handle that resolved one way but not the other would be a trap of its own.
func (g *Graph) ResolveFingerprint(fingerprint string) (model.EntityID, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()

	if id, ok := g.fingerprintOwner(fingerprint); ok {
		return id, true
	}
	if id, ok := g.tombByHash[fingerprint]; ok {
		return id, true
	}
	return "", false
}

// ResolveIdentity finds the entity a real-world identity names: an entity type
// and the identifying attributes a consumer already holds, such as
// host + {host.id: "..."} (ADR 0035). It is what spares a consumer the
// search-then-fetch round trip that teaches it to cache ids in the first place.
//
// The fast path is the same exact identity hash the ingest path uses, with the
// values read as strings — which is what every identifying attribute in the
// vocabulary actually is. An identity keyed on a non-string value (a producer
// may emit one) misses that hash, so the fallback compares canonical display
// strings within the entity type. The cost is stated rather than discovered:
// the fallback scans one type's entities, the same scan find_entities performs,
// and only when the O(1) path has already missed.
func (g *Graph) ResolveIdentity(typ string, identity map[string]string) (model.EntityID, bool) {
	if typ == "" || len(identity) == 0 {
		return "", false
	}
	kvs := make([]model.KeyValue, 0, len(identity))
	for k, v := range identity {
		kvs = append(kvs, model.KeyValue{Key: k, Value: model.StringValue(v)})
	}
	if id, ok := g.ResolveFingerprint(model.Entity{Type: typ, Identity: kvs}.IdentityHash()); ok {
		return id, true
	}

	g.mu.RLock()
	defer g.mu.RUnlock()
	for id := range g.byType[typ] {
		e, ok := g.stored(id)
		if !ok || len(e.Identity) != len(identity) {
			continue
		}
		match := true
		for _, kv := range e.Identity {
			want, given := identity[kv.Key]
			if !given || kv.Value.Display() != want {
				match = false
				break
			}
		}
		if match {
			return id, true
		}
	}
	return "", false
}

// ResolveHandle resolves a consumer-supplied entity handle to a logical id
// (ADR 0035). Three forms, and they cannot be confused for one another:
//
//   - a logical id — no colon, since a ULID is Crockford base32;
//   - an identity fingerprint, "type:hex" — a colon and no "=";
//   - an identity, "type:key=value" or "type:k1=v1,k2=v2" — a colon and a "=".
//
// One argument therefore takes all three and no read surface needs a second
// one. A value containing a comma cannot be written in the third form; that is
// what find_entities is for.
//
// A handle that is none of these passes through unresolved: whether that id
// exists is the caller's own lookup, exactly as before this existed.
func (g *Graph) ResolveHandle(handle string) (model.EntityID, bool) {
	typ, rest, hasColon := strings.Cut(handle, ":")
	switch {
	case !hasColon:
		return model.EntityID(handle), true
	case !strings.Contains(rest, "="):
		return g.ResolveFingerprint(model.StoredType(typ) + ":" + rest)
	}
	typ = model.StoredType(typ)
	identity := make(map[string]string)
	for _, pair := range strings.Split(rest, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k == "" {
			return "", false
		}
		identity[model.StoredKey(typ, k)] = v
	}
	return g.ResolveIdentity(typ, identity)
}

// SnapshotEvents returns synthetic create/add events that, applied in order to a
// fresh graph, reconstruct the current state: an EntityCreated/EntityDeleted
// pair per current tombstone, then every live entity as an EntityCreated, then
// every relation as a RelationAdded. The tombstone pairs preserve the
// identity->id mapping of soft-deleted entities (and its deletion order) so a
// re-asserted identity still resurrects its original id within the grace window
// after a restart (#183); a lone EntityCreated would resurrect the entity, so the
// pairing also keeps it out of the restored live set (#106). The EntityDeleted's
// RecordedAt preserves the grace window: when a tombstone deadline is known and
// the TTL is positive, it is deadline - tombstoneTTL (Apply re-anchors the
// deadline as RecordedAt + the restoring graph's TTL), otherwise it is the
// snapshot time. The given time stamps the events; it is immaterial to
// reconstruction apart from that (Apply ignores event times). Used to write a
// projection snapshot for fast restart (#49).
func (g *Graph) SnapshotEvents(when time.Time) []model.Event {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]model.Event, 0, g.storedCount()+g.st.rels.Len())
	// Tombstone pairs come FIRST: a tombstone and a live entity can share an
	// identity (the producer came back after the grace window and got a new
	// id). Applying the pair after the live entity would clear the live
	// entity's identity index entry, so its next observation would mint a
	// duplicate; applying it before lets the live entity take the identity
	// back, which is the state the graph was in.
	seen := make(map[model.EntityID]struct{}, len(g.tombstones))
	for _, id := range g.tombstones {
		if !g.deleted[id] {
			// Stale queue entry: the id was resurrected or pruned (#140).
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		e := g.dead[id]
		deletedAt := when
		if g.tombstoneTTL > 0 {
			if deadline, ok := g.tombDeadline[id]; ok {
				// Re-anchor the grace window on the original deletion time so a
				// window that elapsed before the restart still arrives expired
				// on the restoring graph (#183).
				deletedAt = deadline.Add(-g.tombstoneTTL)
			}
		}
		out = append(out,
			model.Event{Entity: &model.EntityEvent{
				EventID:       model.NewEventID(),
				ChangeType:    model.EntityCreated,
				Entity:        e,
				EventTime:     when,
				RecordedAt:    when,
				SchemaVersion: model.SchemaVersion,
			}},
			model.Event{Entity: &model.EntityEvent{
				EventID:       model.NewEventID(),
				ChangeType:    model.EntityDeleted,
				Entity:        e,
				EventTime:     when,
				RecordedAt:    deletedAt,
				SchemaVersion: model.SchemaVersion,
			}},
		)
	}
	// Only the live store is written back as live entities: a soft-deleted
	// entity must not be written to the snapshot as live, since its
	// EntityDeleted predates the snapshot sequence and is never replayed, so a
	// bare EntityCreated here resurrects it on restore (#106). Tombstoned
	// entities are emitted as create/delete pairs above instead.
	g.st.ents.Range(func(_ model.EntityID, e model.Entity) bool {
		out = append(out, model.Event{Entity: &model.EntityEvent{
			EventID:       model.NewEventID(),
			ChangeType:    model.EntityCreated,
			Entity:        e,
			EventTime:     when,
			RecordedAt:    when,
			SchemaVersion: model.SchemaVersion,
		}})
		return true
	})
	g.st.rels.Range(func(_ model.RelationID, r model.Relation) bool {
		out = append(out, model.Event{Relation: &model.RelationEvent{
			EventID:       model.NewEventID(),
			ChangeType:    model.RelationAdded,
			Relation:      r,
			EventTime:     when,
			RecordedAt:    when,
			SchemaVersion: model.SchemaVersion,
		}})
		return true
	})
	return out
}

// CountByIdentityValue counts the live entities of typ by the string value of
// one identity key, without copying them: the metrics scrape calls it on every
// tenant, and host.software can hold thousands of entities per host.
func (g *Graph) CountByIdentityValue(typ, key string) map[string]int {
	g.mu.RLock()
	defer g.mu.RUnlock()

	counts := map[string]int{}
	for id := range g.byType[typ] {
		if g.deleted[id] {
			continue
		}
		e, ok := g.liveEntity(id)
		if !ok {
			continue
		}
		value := ""
		for _, kv := range e.Identity {
			if kv.Key != key {
				continue
			}
			// A non-string value cannot be one of the named values, so it is
			// bucketed with a missing one under "".
			if kv.Value.Kind() == model.KindString {
				value = kv.Value.Str()
			}
			break
		}
		counts[value]++
	}
	return counts
}

// EntitiesOfType returns all live entities of the given type using the byType
// index instead of scanning the whole graph. This exists alongside
// ListEntities because the metrics collector calls it on every Prometheus
// scrape and cannot afford a full graph traversal plus allocation of a slice
// sized for the entire graph.
//
// The order is UNSPECIFIED: it follows map iteration. Callers that need a
// stable order must sort, and nothing here may be paginated on it.
func (g *Graph) EntitiesOfType(typ string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()

	ids := g.byType[typ]
	if len(ids) == 0 {
		return nil
	}

	entities := make([]model.Entity, 0, len(ids))
	for id := range ids {
		if g.deleted[id] {
			continue
		}
		if e, ok := g.liveEntity(id); ok {
			entities = append(entities, e)
		}
	}
	return entities
}

// fpAttach records id as the index owner of fingerprint fp. If a different
// live entity currently owns fp, it is moved aside into fpOthers[fp] so it
// can be promoted back if id later detaches. Sharing a fingerprint is rare,
// so fpOthers stays empty in the common case.
func (g *Graph) fpAttach(fp string, id model.EntityID) {
	if prev, ok := g.fingerprintOwner(fp); ok && prev != id {
		if _, live := g.liveEntity(prev); live {
			others := g.fpOthers[fp]
			if others == nil {
				others = make(map[model.EntityID]struct{})
				g.fpOthers[fp] = others
			}
			others[prev] = struct{}{}
		}
	}
	g.st.fps = g.st.fps.Set(fp, id)
	if others := g.fpOthers[fp]; others != nil {
		delete(others, id)
		if len(others) == 0 {
			delete(g.fpOthers, fp)
		}
	}
}

// fpDetach removes id's claim on fingerprint fp. If id was the index owner,
// the smallest remaining live holder in fpOthers[fp] is promoted (smallest
// for determinism) so the fingerprint stays resolvable; otherwise id is
// simply dropped from the overflow set.
func (g *Graph) fpDetach(fp string, id model.EntityID) {
	if owner, ok := g.fingerprintOwner(fp); ok && owner == id {
		g.st.fps = g.st.fps.Delete(fp)
		others := g.fpOthers[fp]
		if len(others) == 0 {
			return
		}
		var next model.EntityID
		for oid := range others {
			if next == "" || oid < next {
				next = oid
			}
		}
		delete(others, next)
		if len(others) == 0 {
			delete(g.fpOthers, fp)
		}
		g.st.fps = g.st.fps.Set(fp, next)
		return
	}
	others := g.fpOthers[fp]
	if others == nil {
		return
	}
	delete(others, id)
	if len(others) == 0 {
		delete(g.fpOthers, fp)
	}
}
