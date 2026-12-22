package change

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

// stateKeys are the descriptive attribute keys whose change is classified as a
// state change rather than a plain attribute update. See ADR 0006. These are
// operational-state keys: a change is causally interesting (surfaced via
// changed_keys / graph_diff), unlike a plain descriptive update. replication.role
// and read_only make a database failover or a read-only flip a first-class state
// change rather than a silent attribute update.
//
// The producer contract is what decides membership, and the contract already
// called hw.state state-bearing while this set did not contain it: a power supply
// going ok -> failed classified exactly like an edited sysLocation. TestStateKeysSet
// pins the membership so that adding or removing a key is a deliberate act rather
// than a divergence nobody sees.
var stateKeys = map[string]struct{}{
	"oper_state":       {},
	"admin_state":      {},
	"status":           {},
	"replication.role": {},
	"read_only":        {},
	"hw.state":         {},
	"ha.role":          {},
}

// Appender persists qualified events. The store satisfies it.
type Appender interface {
	Append(events ...model.Event) error
}

// Subscriber is notified of each qualified event. highPriority is true for
// structural relation add/remove.
type Subscriber func(ev model.Event, highPriority bool)

type Engine struct {
	graph    *projection.Graph
	appender Appender
	now      func() time.Time
	logger   *slog.Logger

	promiseReporter func(producer, entityType string, declared time.Duration)
	discardReporter func(relationType, fromType, toType string)
	// aliasConflictReporter is called when an alias value moves from one
	// canonical candidate to several, making it ambiguous.
	aliasConflictReporter func(attributeKey, aliasValue string)

	obsMu sync.Mutex // serializes observation processing

	// badPromises records entities whose producer declared an implausible
	// interval, so a read surface can say WHICH KIND of "no interval" this is.
	// Without it, a refused promise and an honest absence of promise look the
	// same, and a producer defect hides behind a legitimate-looking answer.
	badPromises map[model.EntityID]badPromise

	// relation reconciliation buffer (opt-in via WithRelationBuffer): edges whose
	// endpoints are not yet present are parked here and retried when later entities
	// arrive, so out-of-order delivery does not drop edges. Guarded by obsMu.
	bufferTTL time.Duration
	pending   []pendingRelation
	// pendingHashes is the set of endpoint identity hashes the parked edges are
	// waiting on, so an entity observation can skip flushPending unless the
	// arriving entity is one some edge actually waits on — instead of rescanning
	// every parked edge on every observation. Rebuilt whenever pending changes.
	pendingHashes map[string]struct{}

	// liveness: per-entity reference counts keyed by SPEAKER — a producer (the
	// agent's service.instance.id; "" for an anonymous/single producer) and the
	// collection method it spoke through — each with an expiry deadline (zero =
	// no interval, explicit-only). An entity is live while any speaker references
	// it; it is deleted only when the last reference is released (explicit delete
	// or interval expiry). See ADR 0019 and refKey.
	//
	// relRefs is the same model for edges, and for the same reason: a shared
	// entity is asserted by several speakers, and an edge one of them declares
	// must not be retracted by another that never declared it. A zero deadline
	// means the speaker asserts the edge with no refresh promise (an embedded
	// edge), so only an explicit removal or the endpoint's death releases it.
	// Guarded by obsMu.
	refs    map[model.EntityID]map[string]liveRef
	relRefs map[model.RelationID]map[string]liveRef

	// lastSpoke is when each speaker last spoke, by engine clock, for the
	// per-producer freshness gauge. It has its own lock so a scrape never waits
	// on an observation batch. See freshness.go.
	freshMu   sync.Mutex
	lastSpoke map[string]time.Time

	// contested tracks, per entity, the distinct display names observed recently,
	// so an identity shared by two producers — whose display name alternates —
	// can be named as a condition. Guarded by obsMu.
	contested map[model.EntityID]*contestedNames

	// aliases is the identity alias index: speaker-asserted equivalences
	// between identity values, recorded from same_as observations and used to
	// resolve relation endpoints that arrive under an alias value. Guarded by
	// obsMu.
	aliases identityAliasIndex

	// batch staging: while a Batch runs, commit stages each event and its
	// projection effects here instead of applying them; the durable append, the
	// projection apply, and the subscriber notifications all happen at flush
	// time, in that order, so neither the graph nor subscribers ever see an
	// event the log did not durably record (#108). Guarded by obsMu.
	staged *staged

	subMu sync.RWMutex
	subs  map[int]Subscriber
	subID int
}

type pendingRelation struct {
	obs      RelationObservation
	deadline time.Time
	// scope is the collection method that ASSERTED this edge, captured when it
	// parked. It must be restored when the edge is finally committed, because the
	// flush runs from whichever entity observation delivered the missing
	// endpoint — a different ScopeLogs block, under a different scope.
	//
	// Without it the edge is keyed, and its relation.added event attributed, to
	// the method that merely completed its endpoints. Harmless while the liveness
	// reference was keyed on the producer alone; a defect since the key became
	// the speaker (#455), because the method that asserted the edge can then no
	// longer retract it: its removal looks for a key nobody wrote, finds nothing,
	// and emits nothing. An embedded edge carries a zero deadline, so no sweep
	// reclaims it either — it lives as long as its endpoints do.
	scope string
}

// liveRef is one armed liveness backstop: the absolute expiry deadline and the
// producer-declared heartbeat interval that armed it. The interval is kept so
// a deadline restored from a snapshot that lapsed during the downtime can be
// raised to one interval after the restart, once; a deadline still in the
// future is extended by at most min(interval, restoreGrace) per restart (see
// RestoreLiveness, floorDeadline). A zero deadline means explicit-only (no
// interval).
//
// The collection method is NOT a field here: it is half of the map key (refKey),
// so there is one place holding it and no way for the two to disagree. It was a
// field first, which is how one producer's methods came to overwrite each
// other's reference.
type liveRef struct {
	deadline time.Time
	interval time.Duration
	// legacy marks a reference restored from a snapshot written BEFORE the key
	// carried the collection method. Its producer is known and its method is
	// unknowable — the format did not record one — which is a different thing
	// from a producer that named no method, and the two are indistinguishable by
	// the key alone: both are the bare producer.
	//
	// It exists because without it a scoped retraction cannot release such a
	// reference: it looks for a key nobody wrote and emits nothing, silently, so
	// every embedded edge existing at an upgrade became non-retractable by its
	// own producer until its endpoints died. Marking them lets a retraction from
	// the same producer release what it is entitled to release, while a
	// runtime-unnamed method keeps its own reference — which ADR 0019 requires,
	// since nothing may retract what it did not assert.
	legacy bool
}

// silencedSpeaker is a lapsed reference's collection method, kept just long
// enough to name it on the expiry event Toise authors. Only the scope and the
// deadline are needed: the deadline decides which of several lapsed speakers is
// the one whose silence is news.
type silencedSpeaker struct {
	producer string
	scope    string
	deadline time.Time
}

// refKey names the SPEAKER of an assertion: a producer and the collection method
// it spoke through. It is the key of the liveness reference maps.
//
// This is the fourth spelling of one key, and the first three each cost a
// production defect, so the shape of the mistake is worth stating rather than
// only its fix. Keyed by entity alone, a producer that merely mentioned an entity
// deleted every edge another producer had declared on it (#396). Keyed by
// producer, a producer running several collection methods had them delete each
// other's edges, and reported only the method that spoke last when asked how a
// fact was collected (#455). Keyed by producer and method, each method diffs
// against what it itself asserted.
//
// Two forms, and they are disjoint by their first byte, which is what makes the
// encoding injective:
//
//   - a producer that named no collection method, and whose id does not begin
//     with the marker, keys on its id ALONE. That is byte for byte what the
//     per-producer form wrote, so a liveness blob from an earlier build restores
//     with no migration and no special case.
//   - anything else carries the marker, the producer's LENGTH, the marker again,
//     then the producer and the method.
//
// The length rather than a separator between the two, because both halves are
// strings the producer chooses — service.instance.id and an OTLP instrumentation
// scope name. A separator is injective only by convention, and a producer that
// sends one inside its own id keys identically to another producer-and-method
// pair; it could then release a reference it never declared, which is the single
// thing ADR 0019's reference counting exists to prevent. Encoding only the
// method's presence is not enough either: an id that is ITSELF a well-formed
// key collides the other way round, which is why an id beginning with the marker
// is encoded too even when there is no method. Both holes were found by the test
// that pins this, in two rounds; neither was reasoned out first.
func refKey(producer, scope string) string {
	if scope == "" && (producer == "" || producer[0] != 0) {
		return producer
	}
	return "\x00" + strconv.Itoa(len(producer)) + "\x00" + producer + scope
}

// StaleAssertedRelations lists the relations from source that this speaker
// (producer and the current collection method) still references but that keep
// does not name, as observations RemoveRelation can release. It lets a
// reconciler that lost its memory of what a source last listed (a restart)
// still retract what the source no longer lists, from references that survive
// the restart.
func (e *Engine) StaleAssertedRelations(source EndpointRef, producer string, keep []RelationObservation) []RelationObservation {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	return e.staleAssertedRelationsLocked(source, producer, keep)
}

func (e *Engine) staleAssertedRelationsLocked(source EndpointRef, producer string, keep []RelationObservation) []RelationObservation {
	fromID, _ := e.resolveEndpoint(source)
	if fromID == "" {
		return nil
	}
	type keepKey struct {
		typ  string
		toID model.EntityID
	}
	kept := make(map[keepKey]struct{}, len(keep))
	for i := range keep {
		toID, _ := e.resolveEndpoint(keep[i].To)
		if toID != "" {
			kept[keepKey{keep[i].Type, toID}] = struct{}{}
		}
	}
	refK := refKey(producer, e.currentScope())
	var out []RelationObservation
	for _, rel := range e.listRelationsTouching(fromID) {
		if rel.From != fromID {
			continue
		}
		if _, ok := kept[keepKey{rel.Type, rel.To}]; ok {
			continue
		}
		if _, held := e.relRefs[rel.ID][refK]; !held {
			continue
		}
		target, ok, _ := e.getEntity(rel.To)
		if !ok {
			continue
		}
		out = append(out, RelationObservation{Type: rel.Type, From: source, To: EndpointRef{Type: target.Type, Identity: target.Identity}, Producer: producer})
	}
	// Sort by relation type then target identity so every replica removes in
	// the same order.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0; j-- {
			a, b := fmt.Sprint(out[j-1].To.Identity), fmt.Sprint(out[j].To.Identity)
			if out[j-1].Type < out[j].Type || (out[j-1].Type == out[j].Type && a <= b) {
				break
			}
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

// carriesAnyCompositeKey reports whether any reference key in the blob names a
// collection method. One is enough: a writer that keyed a single reference by
// speaker knew about methods for all of them, so a bare key beside it is a
// producer that named none rather than a format that recorded none.
func carriesAnyCompositeKey(snap livenessSnapshot) bool {
	for _, speakers := range snap.Refs {
		for key := range speakers {
			if _, scope := splitRefKey(key); scope != "" {
				return true
			}
		}
	}
	for _, speakers := range snap.RelRefs {
		for key := range speakers {
			if _, scope := splitRefKey(key); scope != "" {
				return true
			}
		}
	}
	return false
}

// releaseSpeaker drops the reference of one speaker, and with it any LEGACY
// reference of the same producer — one restored from a snapshot that recorded no
// collection method, whose speaker is therefore this producer under a method
// nobody can name. It reports whether anything was released.
//
// A reference whose producer named no method is NOT legacy and is not touched: it
// is a speaker in its own right, and releasing it from another method's
// retraction would let one speaker retract what another asserted, which is the
// single thing ADR 0019's reference counting exists to prevent.
// reportDiscard hands a given-up edge to the discard reporter. The endpoint
// types travel with it because they are the diagnosis: the relation type alone
// says an edge was lost, the pair of types says which half nothing emits.
func (e *Engine) reportDiscard(obs RelationObservation) {
	if e.discardReporter == nil {
		return
	}
	e.discardReporter(obs.Type, obs.From.Type, obs.To.Type)
}

// inheritedRef gives an edge with no refresh promise of its own the deadline its
// speaker holds on the edge's SOURCE entity. A speaker that holds no reference on
// the source yields the zero deadline the edge would have had anyway: nothing to
// inherit, and refusing the edge is not this function's business.
func (e *Engine) inheritedRef(from model.EntityID, key string) liveRef {
	src, ok := e.refs[from]
	if !ok {
		return liveRef{}
	}
	ref, ok := src[key]
	if !ok {
		// The speaker asserts the edge but not its source — a standalone edge
		// toward someone else's entity. Nothing of this speaker's to inherit.
		return liveRef{}
	}
	return liveRef{deadline: ref.deadline, interval: ref.interval}
}

func releaseSpeaker(refs map[string]liveRef, producer, scope string) bool {
	released := false
	if _, ok := refs[refKey(producer, scope)]; ok {
		delete(refs, refKey(producer, scope))
		released = true
	}
	for key, ref := range refs {
		if !ref.legacy {
			continue
		}
		if p, _ := splitRefKey(key); p == producer {
			delete(refs, key)
			released = true
		}
	}
	return released
}

// splitRefKey reads a speaker back out of its key. A key that does not carry the
// length prefix is a producer that named no collection method — which is also
// every key an earlier build wrote.
func splitRefKey(key string) (producer, scope string) {
	if key == "" || key[0] != 0 {
		return key, ""
	}
	end := strings.IndexByte(key[1:], 0)
	if end < 0 {
		return key, ""
	}
	n, err := strconv.Atoi(key[1 : 1+end])
	if err != nil || n < 0 || 1+end+1+n > len(key) {
		return key, ""
	}
	body := key[1+end+1:]
	return body[:n], body[n:]
}

// staged is a batch's uncommitted unit of work: the events to flush plus an
// overlay of their projection effects. Classification reads consult the overlay
// first (through the engine's matchIdentity/getEntity/getRelation helpers) so
// in-batch observations classify consistently, while the projection itself
// stays untouched until the durable append succeeds.
type staged struct {
	events []stagedEvent

	// scope is the instrumentation scope of the records being routed right now.
	// It is batch state rather than a parameter threaded through every routing
	// function because that is the shape of the data: one scope covers a
	// contiguous run of records, and the ingest loop sets it once per ScopeLogs
	// block before routing them (#394).
	scope string

	entities   map[model.EntityID]model.Entity
	deleted    map[model.EntityID]bool
	byHash     map[string]model.EntityID
	relations  map[model.RelationID]model.Relation
	relRemoved map[model.RelationID]bool

	rollbacks []func()
}

type stagedEvent struct {
	ev model.Event
	hp bool
}

func newStaged() *staged {
	return &staged{
		entities:   make(map[model.EntityID]model.Entity),
		deleted:    make(map[model.EntityID]bool),
		byHash:     make(map[string]model.EntityID),
		relations:  make(map[model.RelationID]model.Relation),
		relRemoved: make(map[model.RelationID]bool),
	}
}

// apply records ev's projection effect on the overlay, mirroring what
// projection.Graph.Apply will do at flush time for the event kinds the engine
// emits.
func (st *staged) apply(ev model.Event) {
	switch {
	case ev.Entity != nil:
		ee := ev.Entity
		switch ee.ChangeType {
		case model.EntityCreated:
			st.entities[ee.Entity.ID] = ee.Entity
			delete(st.deleted, ee.Entity.ID)
			st.byHash[ee.Entity.IdentityHash()] = ee.Entity.ID
		case model.EntityAttributeUpdated, model.EntityStateChanged:
			st.entities[ee.Entity.ID] = ee.Entity
		case model.EntityDeleted:
			st.deleted[ee.Entity.ID] = true
		case model.EntityUnchanged:
			// presence was established by the identity match that classified
			// the observation as unchanged; nothing to overlay.
		}
	case ev.Relation != nil:
		re := ev.Relation
		switch re.ChangeType {
		case model.RelationAdded, model.RelationAttributeChanged:
			st.relations[re.Relation.ID] = re.Relation
			delete(st.relRemoved, re.Relation.ID)
		case model.RelationRemoved:
			delete(st.relations, re.Relation.ID)
			st.relRemoved[re.Relation.ID] = true
		}
	}
}

// errEndpointMissing marks a relation whose endpoint entity is not (yet) present,
// distinguishing a reconcilable out-of-order edge from a real failure.
var errEndpointMissing = errors.New("relation endpoint not found")

// errEndpointsCollapsed marks a relation both of whose endpoints resolve to the
// same entity BECAUSE an alias was substituted. Deliberately not wrapping
// errEndpointMissing: that one means "not yet", and parking is the right answer
// for it. This one can never become true — the alias target of a same_as is its
// own source — so parking it would fill the reconciliation buffer with edges
// that no arrival can resolve, and the full-buffer eviction would then drop
// legitimate edges and count them lost.
var errEndpointsCollapsed = errors.New("relation endpoints collapse to the same entity after alias substitution")

// maxPendingRelations caps the out-of-order reconciliation buffer: every parked
// edge is rescanned on each entity observation, so an unbounded buffer turns a
// chatty producer with broken references into a quadratic ingest cost (#115).
const maxPendingRelations = 4096

// maxContestedDisplayNames caps the distinct display-name values retained per
// entity: once one value recurs after another, the alternation is proven, and
// retaining the rest only grows memory.
const maxContestedDisplayNames = 8

// contestedNames is the recent display-name history of one entity: the last
// name observed, each distinct value with the instant it was last observed, and
// whether a value already recurred after a different one.
type contestedNames struct {
	last      string
	contested bool
	values    map[string]time.Time
}

// Option configures an Engine.
type Option func(*Engine)

// WithClock overrides the clock used to stamp recorded_at (for tests).
// maxPlausibleLivenessPromise bounds the interval a producer may declare.
//
// An interval is not an observed fact, it is a PROMISE: "I will speak again
// within this long". The engine stores facts without arbitrating them (ADR
// 0022), but an impossible promise is not a fact, and believing one is how an
// entity becomes immortal — its deadline never arrives, nothing sweeps it, and
// the resolution block quotes the figure back to a consumer as an upper bound
// on uncertainty.
//
// Production held a host declaring 1347804h (153 years), asserted by a producer
// that sent nothing else and never spoke again. For 56 days the read surface
// answered that two changes less than 153 years apart could not be ordered,
// which is the most authoritative sentence this tool emits and it was nonsense.
//
// A week is far above any real cadence — the agent heartbeats in minutes and
// discovers in hours — and far below every value that has turned out to be a
// unit error. The exact threshold matters little when the observed violation is
// eight thousand times the bound; what matters is that it is finite and that
// crossing it is reported rather than absorbed.
const maxPlausibleLivenessPromise = 7 * 24 * time.Hour

// WithDiscardReporter is called whenever an edge is given up on because an
// endpoint never arrived. Same reasoning as WithPromiseReporter: the drop is
// already logged, and a production tenant discarded 47327 edges in ten days
// without anyone noticing, because a WARN line wakes nobody and the graph shows
// nothing of a relation it never stored.
func WithDiscardReporter(fn func(relationType, fromType, toType string)) Option {
	return func(e *Engine) { e.discardReporter = fn }
}

// WithIdentityAliasConflictReporter is called when an alias value moves from
// one canonical candidate to several, making the alias ambiguous: no
// substitution will use it until a retraction brings it back to one. Called
// once per ambiguity, under the observation lock, like the other reporters.
func WithIdentityAliasConflictReporter(fn func(attributeKey, aliasValue string)) Option {
	return func(e *Engine) { e.aliasConflictReporter = fn }
}

// WithPromiseReporter is called whenever a producer declares an implausible
// liveness interval. The engine takes a callback rather than a metrics
// dependency: a WARN line wakes nobody, which is why the exposure conditions
// are published as a gauge, and the same reasoning applies here.
func WithPromiseReporter(fn func(producer, entityType string, declared time.Duration)) Option {
	return func(e *Engine) { e.promiseReporter = fn }
}

// SetDiscardReporter installs the discard reporter on an engine that is already
// built. The option form only reaches an engine constructed after the callback
// exists, and the owner of the metric is assembled later than the engines: a
// registry opens its persisted tenants at boot, so with the option alone those
// engines keep a nil reporter for their whole life and the series stays at zero
// for exactly the tenants that have data (#525).
//
// The field is read on the observation path under obsMu, so the write takes the
// same lock; the reporter is called from under it too, which is why this must
// never be invoked from a reporter.
func (e *Engine) SetDiscardReporter(fn func(relationType, fromType, toType string)) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	e.discardReporter = fn
}

// SetIdentityAliasConflictReporter installs the conflict reporter on an
// already-built engine, for the same reason the discard one has a setter: a
// stack opened before the reporter exists would otherwise never report, and on
// a production instance every tenant exists at boot.
func (e *Engine) SetIdentityAliasConflictReporter(fn func(attributeKey, aliasValue string)) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	e.aliasConflictReporter = fn
}

// SetPromiseReporter installs the promise reporter on an already-built engine,
// for the reason given on SetDiscardReporter and under the same lock.
func (e *Engine) SetPromiseReporter(fn func(producer, entityType string, declared time.Duration)) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	e.promiseReporter = fn
}

func WithClock(now func() time.Time) Option {
	return func(e *Engine) { e.now = now }
}

// WithLogger sets the logger used for reconciliation warnings.
func WithLogger(l *slog.Logger) Option {
	return func(e *Engine) {
		if l != nil {
			e.logger = l
		}
	}
}

// WithRelationBuffer enables the out-of-order edge reconciliation buffer with the
// given TTL: a relation whose endpoints are not yet present is parked and retried
// as later entities arrive, and dropped (with a warning) if its endpoints have not
// appeared within ttl. A non-positive ttl leaves the buffer disabled (a missing
// endpoint is then a retriable error, the default).
func WithRelationBuffer(ttl time.Duration) Option {
	return func(e *Engine) { e.bufferTTL = ttl }
}

// New returns an engine writing to appender and projecting into graph.
func New(graph *projection.Graph, appender Appender, opts ...Option) *Engine {
	e := &Engine{
		graph:         graph,
		appender:      appender,
		now:           time.Now,
		logger:        slog.Default(),
		subs:          make(map[int]Subscriber),
		refs:          make(map[model.EntityID]map[string]liveRef),
		relRefs:       make(map[model.RelationID]map[string]liveRef),
		pendingHashes: make(map[string]struct{}),
		aliases:       newIdentityAliasIndex(),
		contested:     make(map[model.EntityID]*contestedNames),
	}
	for _, o := range opts {
		o(e)
	}
	// The projection's tombstone grace window must judge "expired" on the same
	// clock the engine stamps events with, so tests with a fake clock stay
	// deterministic (#183).
	graph.SetClock(e.now)
	return e
}

// Subscribe registers fn and returns a function that unsubscribes it.
//
// CONTRACT (#143): fn runs synchronously on the commit path, after the durable
// append, while the engine's observation lock is held. It MUST NOT block — a
// blocking subscriber freezes this tenant's ingestion — and MUST NOT call back
// into the engine (Observe*/Delete*/Sweep/Batch), which would deadlock. Fan
// out to consumers through a bounded queue and count your drops, as the
// GraphQL subscription stream does (it announces gaps in-band); do not do
// consumer work inline here.
func (e *Engine) Subscribe(fn Subscriber) func() {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	id := e.subID
	e.subID++
	e.subs[id] = fn
	return func() {
		e.subMu.Lock()
		defer e.subMu.Unlock()
		delete(e.subs, id)
	}
}

func (e *Engine) notify(ev model.Event, highPriority bool) {
	e.subMu.RLock()
	defer e.subMu.RUnlock()
	for _, fn := range e.subs {
		fn(ev, highPriority)
	}
}

// matchIdentity, getEntity, getRelation, and listRelationsTouching are the
// classification reads: they see the batch's staged effects layered over the
// projection, so in-batch observations classify as if earlier staged events
// were already applied, without the projection running ahead of the log.

func (e *Engine) matchIdentity(typ string, identity []model.KeyValue) (model.EntityID, bool) {
	st := e.staged
	if st == nil {
		return e.graph.MatchIdentity(typ, identity)
	}
	hash := (model.Entity{Type: typ, Identity: identity}).IdentityHash()
	if id, ok := st.byHash[hash]; ok {
		if st.deleted[id] {
			return "", false
		}
		return id, true
	}
	if id, ok := e.graph.MatchIdentity(typ, identity); ok && !st.deleted[id] {
		return id, true
	}
	return "", false
}

// matchTombstone resolves a soft-deleted entity's id for resurrection, layering
// the batch's staged effects over the projection like matchIdentity: an id
// deleted earlier in this same batch must not be resurrected by a later
// observation in it.
func (e *Engine) matchTombstone(typ string, identity []model.KeyValue) (model.EntityID, bool) {
	id, ok := e.graph.MatchTombstone(typ, identity)
	if !ok {
		return "", false
	}
	if st := e.staged; st != nil && st.deleted[id] {
		return "", false
	}
	return id, true
}

func (e *Engine) getEntity(id model.EntityID) (model.Entity, bool, bool) {
	st := e.staged
	if st == nil {
		return e.graph.GetEntity(id)
	}
	if ent, ok := st.entities[id]; ok {
		return ent, true, st.deleted[id]
	}
	ent, ok, deleted := e.graph.GetEntity(id)
	return ent, ok, deleted || st.deleted[id]
}

func (e *Engine) getRelation(id model.RelationID) (model.Relation, bool) {
	st := e.staged
	if st != nil {
		if st.relRemoved[id] {
			return model.Relation{}, false
		}
		if r, ok := st.relations[id]; ok {
			return r, true
		}
	}
	return e.graph.GetRelation(id)
}

// listRelationsTouching returns the deduplicated edges incident to id, staged
// versions taking precedence over the projection's, staged removals excluded.
func (e *Engine) listRelationsTouching(id model.EntityID) []model.Relation {
	st := e.staged
	var out []model.Relation
	seen := make(map[model.RelationID]struct{})
	if st != nil {
		for _, r := range st.relations {
			if r.From == id || r.To == id {
				out = append(out, r)
				seen[r.ID] = struct{}{}
			}
		}
	}
	for _, r := range e.graph.RelationsTouching(id, "") {
		if _, dup := seen[r.ID]; dup {
			continue
		}
		seen[r.ID] = struct{}{}
		if st != nil && st.relRemoved[r.ID] {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// EntityObservation is an entity's observed state at a point in time.
type EntityObservation struct {
	Type       string
	Identity   []model.KeyValue
	Attributes []model.KeyValue
	SchemaURL  string
	EventTime  time.Time
	// Interval is the producer's heartbeat cadence. When > 0 it arms a liveness
	// backstop: if the entity is not re-asserted within Interval, Sweep expires it
	// (a missed-delete safety net, not the primary delete signal). The producer
	// should size Interval to include slack for jitter/a missed heartbeat.
	Interval time.Duration
	// Producer identifies the observing agent (its service.instance.id). Liveness
	// is reference-counted per producer: an entity stays live while any producer
	// references it (ADR 0019). Empty means a single anonymous producer.
	Producer string
	// DeleteReason is the producer's motive on an entity.delete
	// (entity.delete.reason), an open enum kept verbatim. Only consulted on the
	// delete path; ignored on state observations.
	DeleteReason string
}

// EndpointRef references a relation endpoint by its entity identity.
type EndpointRef struct {
	Type     string
	Identity []model.KeyValue
}

// RelationObservation is an observed relation between two entities.
type RelationObservation struct {
	Type       string
	From       EndpointRef
	To         EndpointRef
	Attributes []model.KeyValue
	EventTime  time.Time
	// Producer is the asserting agent's service.instance.id, as for an entity
	// observation. The edge is reference-counted per producer: it survives while
	// any producer asserts it, so one producer's silence never retracts another's
	// edge. Empty means a single anonymous producer.
	Producer string
	// Interval, when > 0, arms the same liveness backstop as for entities: an edge
	// not re-asserted within Interval is expired (relation.removed) by Sweep.
	Interval time.Duration
	// SourceInterval, when > 0, is the re-emit cadence of the source entity. It
	// only sizes how long an out-of-order edge stays parked in the reconciliation
	// buffer — so a missing endpoint has a full re-emit cycle to arrive before the
	// edge is dropped. Unlike Interval it never arms a liveness backstop, which is
	// why embedded edges (no per-edge liveness, see ingest reconciler) can set it.
	SourceInterval time.Duration
}

// ObserveEntity classifies an entity observation, persists the qualified event,
// updates the projection, and notifies subscribers. It always emits an event
// (an unchanged observation produces an entity.unchanged heartbeat).
func (e *Engine) ObserveEntity(obs EntityObservation) (model.Event, error) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	return e.observeEntityLocked(obs)
}

func (e *Engine) observeEntityLocked(obs EntityObservation) (model.Event, error) {
	id, found := e.matchIdentity(obs.Type, obs.Identity)

	var (
		ct          model.ChangeType
		entityID    model.EntityID
		changedKeys []string
		// The display name BEFORE this observation. It has to be read here, while
		// the previous state is still in hand: by the time the event is committed
		// the projection already answers with the new name, and the comparison
		// would be the new name against itself.
		prevName string
	)
	switch {
	case !found:
		// Resurrection: a re-asserted identity within the tombstone grace window
		// reclaims its original logical id, so entity_history stays continuous
		// across a producer outage instead of fragmenting across ULIDs (#183).
		if rid, ok := e.matchTombstone(obs.Type, obs.Identity); ok {
			ct, entityID = model.EntityCreated, rid
		} else {
			ct, entityID = model.EntityCreated, model.NewEntityID()
		}
	default:
		entityID = id
		existing, _, _ := e.getEntity(id)
		prevName = model.DisplayName(existing)
		changed, stateChanged := diffAttributes(existing.Attributes, obs.Attributes)
		switch {
		case len(changed) == 0:
			ct = model.EntityUnchanged
		case stateChanged:
			ct = model.EntityStateChanged
		default:
			ct = model.EntityAttributeUpdated
		}
		changedKeys = changed
	}

	ev := model.Event{Entity: &model.EntityEvent{
		EventID:    model.NewEventID(),
		ChangeType: ct,
		Entity: model.Entity{
			ID:         entityID,
			Type:       obs.Type,
			Identity:   obs.Identity,
			Attributes: obs.Attributes,
			SchemaURL:  obs.SchemaURL,
		},
		EventTime:     obs.EventTime,
		RecordedAt:    e.now(),
		SchemaVersion: model.SchemaVersion,
		ChangedKeys:   changedKeys,
		Scope:         e.currentScope(),
		Producer:      obs.Producer,
	}}
	if err := e.commit(ev, false); err != nil {
		return model.Event{}, err
	}
	// Record this speaker's reference, with its expiry deadline (zero = no
	// interval, released only by an explicit delete). See ADR 0019.
	speakers := e.refs[entityID]
	if speakers == nil {
		speakers = make(map[string]liveRef)
		e.refs[entityID] = speakers
	}
	key := refKey(obs.Producer, e.currentScope())
	if iv := e.promise(entityID, obs.Type, obs.Producer, obs.Interval); iv > 0 {
		speakers[key] = liveRef{deadline: e.now().Add(iv), interval: iv}
	} else {
		speakers[key] = liveRef{}
	}
	e.noteSpoke(obs.Producer, e.currentScope())
	e.trackDisplayName(entityID, obs, prevName)
	// A new/updated entity may be the missing endpoint of a parked edge — but
	// only retry the buffer when this entity is one some edge actually waits on,
	// rather than rescanning every parked edge on every observation.
	if len(e.pending) > 0 {
		h := (model.Entity{Type: obs.Type, Identity: obs.Identity}).IdentityHash()
		if _, waited := e.pendingHashes[h]; waited {
			e.flushPending()
		}
	}
	return ev, nil
}

// trackDisplayName records the observed display name of an entity. An entry is
// created only when the name actually changed from the entity's previous state,
// so a stable entity costs nothing. The caller must hold obsMu.
func (e *Engine) trackDisplayName(id model.EntityID, obs EntityObservation, prev string) {
	// The whole entity, not just its attributes: the registry's cascade falls
	// back to identity keys for several types, so a name derived from attributes
	// alone is a different name from the one any reader is served.
	name := model.DisplayName(model.Entity{Type: obs.Type, Identity: obs.Identity, Attributes: obs.Attributes})
	if name == "" {
		return
	}
	if prev == "" {
		prev = name
	}
	now := e.now()
	c := e.contested[id]
	if c == nil {
		if name == prev {
			return
		}
		c = &contestedNames{values: make(map[string]time.Time, 2)}
		if prev != "" {
			c.values[prev] = now
		}
		c.values[name] = now
		c.last = name
		e.contested[id] = c
		return
	}
	if name == c.last {
		c.values[name] = now
		return
	}
	if _, seen := c.values[name]; seen {
		c.contested = true
	}
	if len(c.values) >= maxContestedDisplayNames {
		// At the cap the condition is already established by the COUNT: that many
		// distinct display names inside one liveness window is not a sequence of
		// renames. Latching here matters because the eviction below would
		// otherwise drop a value before it had the chance to recur, so an
		// identity contested by more speakers than the cap would read as clean.
		c.contested = true
		oldestValue, oldestAt := "", time.Time{}
		for v, at := range c.values {
			if oldestValue == "" || at.Before(oldestAt) {
				oldestValue, oldestAt = v, at
			}
		}
		delete(c.values, oldestValue)
	}
	c.values[name] = now
	c.last = name
}

// ContestedDisplayNames reports how many live entities took more than one
// distinct display name within their own declared liveness interval.
func (e *Engine) ContestedDisplayNames() int {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	n := 0
	for _, c := range e.contested {
		if c.contested {
			n++
		}
	}
	return n
}

// ObservationInterval returns how often this entity is currently observed: the
// COARSEST interval among the producers that reference it, and whether any of
// them declared one at all.
//
// It is the resolution of every timestamp Toise reports about that entity.
// event_time is when a producer OBSERVED a fact, not when the fact became true,
// so the truth lies somewhere in the interval before it — and two changes closer
// together than the interval cannot be ordered from their timestamps at all.
// Consumers have drawn causal conclusions from sub-interval gaps and been wrong;
// the number is knowable here, so it is published rather than left to be
// guessed (the #346 posture: carry the meaning, not just the value).
//
// The coarsest, not the finest, because it is the bound a consumer may rely on:
// a second producer reporting faster does not make the slower one's observations
// more precise. Live producers only — an entity no one references any more has
// no current cadence, and a past one is not recoverable from the log, since the
// interval is liveness state and was never an event field.
// AssertingProducers lists the producers currently asserting an entity, sorted,
// as the per-producer reference counting already holds them (ADR 0019). The
// engine knew which scope observed a fact and no read surface returned it
// (#394): a consumer looking at a suspect value could not tell whether one
// producer said it or three agreed, nor which one to go and ask.
//
// It reports live references only. A producer that released its reference is
// gone from this list, which is the point: the question is who is asserting the
// entity now, not who ever did.
func (e *Engine) AssertingProducers(id model.EntityID) []string {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	return producersOf(e.refs[id])
}

// producersOf names the distinct producers in a reference set, sorted. One
// producer running several collection methods holds several references and must
// still be named once: the question is who asserts this, not how many ways.
func producersOf(speakers map[string]liveRef) []string {
	seen := make(map[string]struct{}, len(speakers))
	out := make([]string, 0, len(speakers))
	for key := range speakers {
		producer, _ := splitRefKey(key)
		if producer == "" {
			// The anonymous producer: a pre-refcount snapshot restores under it,
			// and naming it would invent an identity the data does not carry.
			continue
		}
		if _, dup := seen[producer]; dup {
			continue
		}
		seen[producer] = struct{}{}
		out = append(out, producer)
	}
	sort.Strings(out)
	return out
}

// scopesOf names the distinct collection methods in a reference set, sorted. A
// reference whose speaker named no method contributes nothing rather than an
// empty string: an unnamed method in the list would read as a collector with no
// name, where its absence reads as not recorded.
func scopesOf(speakers map[string]liveRef) []string {
	seen := make(map[string]struct{}, len(speakers))
	out := make([]string, 0, len(speakers))
	for key := range speakers {
		_, scope := splitRefKey(key)
		if scope == "" {
			continue
		}
		if _, dup := seen[scope]; dup {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	sort.Strings(out)
	return out
}

// RelationAssertingProducers names the producers currently asserting an edge,
// sorted. RelationAssertingScopes answers the other half: not who sends the
// edge but HOW it was collected.
//
// Both exist because an edge with several sources is the normal case once a
// producer runs several collection methods, and the two questions have different
// answers. A link an adjacency protocol states and a link inferred from a
// forwarding table are both a connected_to; told apart, one is a measurement and
// the other a correlation, and a consumer drawing a map needs to draw them
// differently (#455).
func (e *Engine) RelationAssertingProducers(id model.RelationID) []string {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	out := producersOf(e.relRefs[id])
	return out
}

// RelationAssertingScopes names the collection methods currently asserting an
// edge, deduplicated and sorted. A reference recorded before scopes were kept on
// edges contributes nothing rather than an empty string: an unnamed scope reads
// as a collector with no name, where its absence reads as not recorded.
func (e *Engine) RelationAssertingScopes(id model.RelationID) []string {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	return scopesOf(e.relRefs[id])
}

// AssertingScopes names the COLLECTION METHODS currently asserting an entity,
// deduplicated and sorted.
//
// AssertingProducers answers "who sends this", at the resource grain the
// reference counting is keyed on. This answers "how was it collected", which is
// the grain the producer contract makes normative and the grain a producer
// debugs in: an entity asserted by both snmp-route and snmp-lldp is a different
// situation from one asserted twice by the same method from two agents (#394).
//
// A producer that asserted the entity before scopes were recorded contributes
// nothing rather than an empty string: an unnamed scope in the list would read
// as a collector with no name, where its absence reads as not recorded.
// AnonymousReferences counts this entity's references whose producer sent no
// identity. They are deliberately absent from AssertingProducers — naming one
// would invent an identity the data does not carry — which leaves an empty
// asserted_by covering two situations: nothing asserts the entity, or something
// asserts it anonymously. The second is the worse of the two and it renders as
// the first, so a read surface needs the count to tell them apart (#507).
func (e *Engine) AnonymousReferences(id model.EntityID) int {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	n := 0
	for key := range e.refs[id] {
		if producer, _ := splitRefKey(key); producer == "" {
			n++
		}
	}
	return n
}

// AnonymousReferenceEntities counts the live entities carrying at least one
// producer reference with no identity. An empty asserted_by on such an entity
// does not mean unclaimed: something asserts it anonymously, so there is
// nobody to ask about a suspect value and no named producer can ever release
// it. The fleet-wide total was unknown because the only way to spot one was a
// contradiction between two fields.
func (e *Engine) AnonymousReferenceEntities() int {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	n := 0
	for _, speakers := range e.refs {
		for key := range speakers {
			if producer, _ := splitRefKey(key); producer == "" {
				n++
				break
			}
		}
	}
	return n
}

func (e *Engine) AssertingScopes(id model.EntityID) []string {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	return scopesOf(e.refs[id])
}

// badPromise is an interval a producer declared that cannot be a promise.
type badPromise struct {
	declared time.Duration
	producer string
}

// promise returns the deadline interval to honor for a declared one. An
// implausible value yields zero — the entity then has NO liveness promise,
// which is the truth — and is reported, never absorbed. The caller must hold
// obsMu.
func (e *Engine) promise(id model.EntityID, typ, producer string, declared time.Duration) time.Duration {
	if declared <= maxPlausibleLivenessPromise {
		if id != "" && e.badPromises != nil {
			delete(e.badPromises, id)
		}
		return declared
	}
	// A relation passes no id: there is no per-edge read surface to tell the two
	// kinds of absence apart, so the log and the report carry it alone.
	if id != "" {
		if e.badPromises == nil {
			e.badPromises = map[model.EntityID]badPromise{}
		}
		e.badPromises[id] = badPromise{declared: declared, producer: producer}
	}
	e.logger.Warn("refusing an implausible liveness promise: the entity has NO cadence rather than a false one",
		"entity_type", typ, "producer", producer, "declared", declared.String(), "max", maxPlausibleLivenessPromise.String())
	if e.promiseReporter != nil {
		e.promiseReporter(producer, typ, declared)
	}
	return 0
}

// ImplausiblePromise reports an interval this entity's producer declared and
// the engine refused. A read surface needs it to distinguish "nobody promised a
// cadence" from "somebody promised an impossible one": the second is a producer
// defect and must not read as the first.
func (e *Engine) ImplausiblePromise(id model.EntityID) (time.Duration, string, bool) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	bp, ok := e.badPromises[id]
	return bp.declared, bp.producer, ok
}

func (e *Engine) ObservationInterval(id model.EntityID) (time.Duration, bool) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	return e.livenessIntervalLocked(id)
}

// livenessIntervalLocked returns the coarsest declared interval among the
// entity's live references, and whether any was declared. The caller must hold
// obsMu.
func (e *Engine) livenessIntervalLocked(id model.EntityID) (time.Duration, bool) {
	var coarsest time.Duration
	for _, ref := range e.refs[id] {
		if ref.interval > coarsest {
			coarsest = ref.interval
		}
	}
	return coarsest, coarsest > 0
}

// DeleteEntity releases this producer's reference to an entity matched by
// identity. The entity is actually deleted (entity.deleted + cascade) only when
// the last producer has released it; while another producer still references it,
// the delete is a silent release with no event (ADR 0019). No matching entity
// means no event.
func (e *Engine) DeleteEntity(obs EntityObservation) (ev model.Event, emitted bool, err error) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	return e.deleteEntityLocked(obs)
}

func (e *Engine) deleteEntityLocked(obs EntityObservation) (ev model.Event, emitted bool, err error) {
	id, found := e.matchIdentity(obs.Type, obs.Identity)
	if !found {
		return model.Event{}, false, nil
	}
	// Release this SPEAKER; if any other reference survives — another producer, or
	// another collection method of this same producer — the entity stays live.
	// A removal speaks for the method that sends it and for no other: one
	// collector losing sight of something is not the producer retracting it.
	if speakers, ok := e.refs[id]; ok {
		releaseSpeaker(speakers, obs.Producer, e.currentScope())
		if len(speakers) > 0 {
			return model.Event{}, false, nil
		}
		delete(e.refs, id)
	}
	ev = model.Event{Entity: &model.EntityEvent{
		EventID:    model.NewEventID(),
		ChangeType: model.EntityDeleted,
		Entity: model.Entity{
			ID:         id,
			Type:       obs.Type,
			Identity:   obs.Identity,
			Attributes: obs.Attributes,
			SchemaURL:  obs.SchemaURL,
		},
		EventTime:     obs.EventTime,
		RecordedAt:    e.now(),
		SchemaVersion: model.SchemaVersion,
		DeleteReason:  obs.DeleteReason,
		DeleteSource:  model.DeleteSourceProducer,
		Scope:         e.currentScope(),
		Producer:      obs.Producer,
	}}
	if err := e.commit(ev, false); err != nil {
		return model.Event{}, false, err
	}
	delete(e.contested, id)
	// The delete emitted; surface any cascade error so a failed edge removal is
	// retried (idempotent) rather than silently dropped.
	_, rerr := e.removeIncidentRelations(id, obs.EventTime)
	return ev, true, rerr
}

// removeIncidentRelations emits relation.removed for every edge touching id: an
// edge to a deleted entity is meaningless, so edge liveness is derived from its
// endpoints (a deleted node takes its edges with it). The caller must hold obsMu.
func (e *Engine) removeIncidentRelations(id model.EntityID, when time.Time) (int, error) {
	n := 0
	var errs []error
	for _, rel := range e.listRelationsTouching(id) {
		ev := e.relationEvent(model.RelationRemoved, rel, when, model.DeleteSourceCascade, "")
		if err := e.commit(ev, rel.Structural); err != nil {
			e.logger.Error("failed to remove edge of deleted entity", "relation_id", rel.ID, "err", err)
			errs = append(errs, fmt.Errorf("removing edge %s of deleted %s: %w", rel.ID, id, err))
			continue
		}
		if prev, ok := e.relRefs[rel.ID]; ok {
			delete(e.relRefs, rel.ID)
			e.onStagedRollback(func() { e.relRefs[rel.ID] = prev })
		}
		n++
	}
	return n, errors.Join(errs...)
}

// onStagedRollback registers fn on the currently staged batch so that a failed
// flush can undo a liveness-bookkeeping mutation made while the batch was
// staged. Outside a sweep there is no staged batch and fn is dropped: the
// caller has already committed (or failed) on its own.
func (e *Engine) onStagedRollback(fn func()) {
	if e.staged != nil {
		e.staged.rollbacks = append(e.staged.rollbacks, fn)
	}
}

// SweepResult reports what one liveness pass expired, entities and edges kept
// apart. The ratio is itself a triage signal: a pass that expired one entity and
// cascaded twenty edges reads nothing like one that expired twenty entities, and
// a single total hides which of the two happened (#309).
type SweepResult struct {
	Entities  int
	Relations int
}

// Total is the number of things expired, both kinds together.
func (r SweepResult) Total() int { return r.Entities + r.Relations }

// Sweep expires entities whose liveness backstop has lapsed: an entity observed
// or edge with an interval that has not been re-asserted within it is soft-deleted
// (entity.deleted / relation.removed), as a safety net for missed explicit deletes
// (crash, host off, network partition). It returns the entities and edges
// expired counted separately, and any commit errors joined: a failed commit is
// logged and skipped (the pass stays resilient and retries next tick) but also
// returned, so the maintenance metric's error outcome is reachable instead of
// structurally impossible. Drive it from a periodic ticker.
func (e *Engine) Sweep() (SweepResult, error) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	// Stage every expiry into one durable batch: a mass expiry (a producer dies
	// and its whole subtree lapses at once) otherwise costs one fsync per entity
	// and edge, stalling ingestion for the duration. commit() sees the staged
	// slot and buffers instead of appending per event (C1/C5). Liveness
	// bookkeeping (refs, relRefs, contested) is mutated directly below, but
	// every mutation registers its undo on the staged batch: on a failed flush
	// the reference changes are rolled back, so the next Sweep retries the same
	// expiries against the still-live projection (the re-inserted refs are
	// still lapsed).
	st := newStaged()
	e.staged = st

	now := e.now()
	var res SweepResult
	var errs []error

	// Drop each producer reference whose interval has lapsed; an entity with no
	// surviving reference is expired (ADR 0019).
	var orphaned []model.EntityID
	// The scope that went silent, remembered as its reference is dropped: the
	// expiry event is authored by Toise, so without capturing it here the
	// collection method that stopped speaking dies with the ref — and that is the
	// question a producer asks when entities vanish (#394).
	//
	// When several producers lapse together, the one with the LATEST deadline
	// wins: it is the collector that spoke most recently, so it is the one whose
	// silence is news. An earlier one had already been quiet.
	silenced := make(map[model.EntityID]silencedSpeaker)
	for id, speakers := range e.refs {
		for key, ref := range speakers {
			if !ref.deadline.IsZero() && now.After(ref.deadline) {
				if prev, seen := silenced[id]; !seen || ref.deadline.After(prev.deadline) {
					producer, scope := splitRefKey(key)
					silenced[id] = silencedSpeaker{producer: producer, scope: scope, deadline: ref.deadline}
				}
				delete(speakers, key)
				e.onStagedRollback(func() {
					if _, ok := e.refs[id]; !ok {
						e.refs[id] = speakers
					}
					speakers[key] = ref
				})
			}
		}
		if len(speakers) == 0 {
			orphaned = append(orphaned, id)
		}
	}
	for _, id := range orphaned {
		ent, ok, deleted := e.graph.GetEntity(id)
		if !ok || deleted {
			if prev, ok := e.refs[id]; ok {
				delete(e.refs, id)
				e.onStagedRollback(func() { e.refs[id] = prev })
			}
			if prev, ok := e.contested[id]; ok {
				delete(e.contested, id)
				e.onStagedRollback(func() { e.contested[id] = prev })
			}
			continue
		}
		ev := model.Event{Entity: &model.EntityEvent{
			EventID:       model.NewEventID(),
			ChangeType:    model.EntityDeleted,
			Entity:        ent, // last-known state
			EventTime:     now,
			RecordedAt:    now,
			SchemaVersion: model.SchemaVersion,
			DeleteSource:  model.DeleteSourceLivenessExpiry,
			Scope:         silenced[id].scope,
			Producer:      silenced[id].producer,
		}}
		if err := e.commit(ev, false); err != nil {
			e.logger.Error("failed to expire stale entity", "id", id, "err", err)
			errs = append(errs, fmt.Errorf("expiring stale entity %s: %w", id, err))
			// commit cannot fail while a batch is staged; this branch only
			// guards the unstaged form.
			continue
		}
		if prev, ok := e.refs[id]; ok {
			delete(e.refs, id)
			e.onStagedRollback(func() { e.refs[id] = prev })
		}
		if prev, ok := e.contested[id]; ok {
			delete(e.contested, id)
			e.onStagedRollback(func() { e.contested[id] = prev })
		}
		e.logger.Warn("expired stale entity: no producer heartbeat within its interval",
			"entity_type", ent.Type, "entity_id", id)
		res.Entities++
		rn, rerr := e.removeIncidentRelations(id, now) // edges die with their node
		res.Relations += rn
		if rerr != nil {
			errs = append(errs, rerr)
		}
	}

	// Forget display-name values older than the entity's declared liveness
	// interval; an entity with no retained value loses its entry entirely.
	for id, c := range e.contested {
		if interval, ok := e.livenessIntervalLocked(id); ok {
			for v, at := range c.values {
				if now.After(at.Add(interval)) {
					delete(c.values, v)
					e.onStagedRollback(func() { c.values[v] = at })
				}
			}
		}
		if len(c.values) == 0 {
			if prev, ok := e.contested[id]; ok {
				delete(e.contested, id)
				e.onStagedRollback(func() { e.contested[id] = prev })
			}
		}
	}

	// Expire parked out-of-order edges past their TTL: flushPending only runs on
	// entity observations, so without this a quiet instance never drops them.
	if len(e.pending) > 0 {
		kept := e.pending[:0]
		for i := range e.pending {
			if now.After(e.pending[i].deadline) {
				// Through dropPendingRelation, like the flush path: an alias
				// declaration whose belief was retained is not a lost edge, and
				// counting it here would have made the discard counter read high
				// for exactly the quiet instances this branch exists to serve.
				e.dropPendingRelation(e.pending[i].obs)
				continue
			}
			kept = append(kept, e.pending[i])
		}
		e.pending = kept
		e.rebuildPendingHashes()
	}

	// Drop each producer reference whose interval has lapsed; an edge with no
	// surviving reference is expired. A zero deadline never lapses, so an edge
	// asserted without a refresh promise stays until it is removed explicitly or
	// its endpoint dies — the pre-existing behavior of an embedded edge.
	var expiredRelations []model.RelationID
	for id, speakers := range e.relRefs {
		for key, ref := range speakers {
			if !ref.deadline.IsZero() && now.After(ref.deadline) {
				delete(speakers, key)
				e.onStagedRollback(func() {
					if _, ok := e.relRefs[id]; !ok {
						e.relRefs[id] = speakers
					}
					speakers[key] = ref
				})
			}
		}
		if len(speakers) == 0 {
			expiredRelations = append(expiredRelations, id)
		}
	}
	for _, id := range expiredRelations {
		rel, ok := e.graph.GetRelation(id)
		if !ok {
			if prev, ok := e.relRefs[id]; ok {
				delete(e.relRefs, id)
				e.onStagedRollback(func() { e.relRefs[id] = prev })
			}
			continue
		}
		ev := e.relationEvent(model.RelationRemoved, rel, now, model.DeleteSourceLivenessExpiry, "")
		if err := e.commit(ev, rel.Structural); err != nil {
			e.logger.Error("failed to expire stale relation", "id", id, "err", err)
			errs = append(errs, fmt.Errorf("expiring stale relation %s: %w", id, err))
			continue
		}
		if prev, ok := e.relRefs[id]; ok {
			delete(e.relRefs, id)
			e.onStagedRollback(func() { e.relRefs[id] = prev })
		}
		e.logger.Warn("expired stale relation: not re-asserted within its interval",
			"relation_type", rel.Type, "relation_id", id)
		res.Relations++
	}

	if ferr := e.flushStaged(st); ferr != nil {
		// The batch is atomic: on a failed flush nothing was persisted or applied,
		// so nothing was expired. The rollbacks above restore the liveness
		// bookkeeping this pass mutated, so report zero and let the next sweep
		// retry the same expiries against the still-live projection.
		errs = append(errs, ferr)
		res = SweepResult{}
	}

	// Bound the resurrection grace window in time: drop tombstones a producer
	// did not return to claim (#183). Not counted (no event is emitted — the
	// entity was already soft-deleted). Runs after the flush so it judges the
	// tombstones this sweep just applied.
	// Expire lapsed alias-equivalence references; a claim whose last speaker
	// went silent disappears from the index. One speaker's silence never
	// retracts another speaker's claim.
	e.aliases.sweep(now)
	e.pruneSpeakers()

	e.graph.PruneTombstones()
	return res, errors.Join(errs...)
}

// ObserveRelation classifies an observed relation. It emits relation.added for a
// new relation or relation.attribute_changed when an existing relation's
// attributes differ. If the relation already exists unchanged, no event is
// emitted (emitted=false).
func (e *Engine) ObserveRelation(obs RelationObservation) (ev model.Event, emitted bool, err error) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	return e.observeRelationBuffered(obs)
}

// observeRelationBuffered runs observeRelationLocked and parks an out-of-order
// edge when the reconciliation buffer is enabled. The caller must hold obsMu.
func (e *Engine) observeRelationBuffered(obs RelationObservation) (model.Event, bool, error) {
	// The equivalence a same_as asserts is read from the OBSERVATION, not from a
	// stored relation: the alias endpoint of the edge itself usually does not
	// exist yet, so the edge is given up on while the belief is retained here.
	//
	// It is recorded HERE and not in observeRelationLocked because flushPending
	// replays parked edges through that one: recording there would refresh a
	// speaker's deadline on every replay, and an equivalence would outlive the
	// silence that was supposed to retract it.
	if obs.Type == model.RelSameAs {
		e.recordAliasLocked(obs)
	}
	ev, emitted, err := e.observeRelationLocked(obs)
	if errors.Is(err, errEndpointsCollapsed) {
		// Not parked: no arrival can resolve it. Counted like any lost edge
		// unless it is an alias declaration whose belief was retained.
		e.dropPendingRelation(obs)
		return model.Event{}, false, nil
	}
	if err != nil && e.bufferTTL > 0 && errors.Is(err, errEndpointMissing) {
		// Out-of-order edge: park it and retry as later entities arrive, instead
		// of failing. Not an error to the caller.
		if len(e.pending) >= maxPendingRelations {
			oldest := e.pending[0].obs
			e.pending = e.pending[1:]
			// Counted like a TTL expiry, and for a stronger reason: this loss is
			// load-induced, so it arrives in bursts precisely when an operator is
			// least able to spot it in a log. Leaving it out made the counter read
			// zero under the one condition that drops edges fastest.
			e.reportDiscard(oldest)
			e.logger.Warn("pending-relation buffer full: dropping the oldest parked edge",
				"relation_type", oldest.Type, "from_type", oldest.From.Type, "to_type", oldest.To.Type,
				"cap", maxPendingRelations)
		}
		// Hold the parked edge for at least one re-emit cycle of its source when the
		// source reports an interval: a slower-than-bufferTTL cadence (a host
		// re-asserted every ~2 min while bufferTTL is 30s) would otherwise see the
		// edge swept before its missing endpoint's next heartbeat, dropping it for a
		// full cycle (toise-dev/toise#269).
		hold := e.bufferTTL
		if obs.SourceInterval > hold {
			hold = obs.SourceInterval
		}
		e.pending = append(e.pending, pendingRelation{obs: obs, deadline: e.now().Add(hold), scope: e.currentScope()})
		e.rebuildPendingHashes()
		return model.Event{}, false, nil
	}
	return ev, emitted, err
}

// observeRelationLocked resolves, classifies, and commits a relation. The caller
// must hold obsMu. It does not buffer — that is ObserveRelation's concern.
func (e *Engine) observeRelationLocked(obs RelationObservation) (model.Event, bool, error) {
	from, to, err := e.resolveEndpoints(obs.From, obs.To)
	if err != nil {
		return model.Event{}, false, err
	}
	rel := model.NewRelation(obs.Type, from, to, obs.Attributes...)

	// Record this producer's reference, with its expiry deadline (zero = no
	// interval, explicit-only), even when the observation is otherwise unchanged
	// — re-asserting an edge resets that producer's deadline. Another producer's
	// reference is left alone.
	refs := e.relRefs[rel.ID]
	if refs == nil {
		refs = make(map[string]liveRef)
		e.relRefs[rel.ID] = refs
	}
	key := refKey(obs.Producer, e.currentScope())
	if iv := e.promise("", obs.Type, obs.Producer, obs.Interval); iv > 0 {
		refs[key] = liveRef{deadline: e.now().Add(iv), interval: iv}
	} else {
		// An EMBEDDED edge carries no interval of its own: it exists only as a
		// descriptor inside its source entity's payload, so its liveness is
		// DERIVED. That used to mean a zero deadline, which never lapses — sound
		// while entity death was the only way its last asserter could vanish, and
		// broken by the speaker key: a SHARED entity does not die when one
		// speaker withdraws, so that speaker's edge reference became unreachable.
		// Measured in production: an edge asserted by a producer that had
		// explicitly declared its source gone, held for as long as the endpoints
		// lived (#504).
		//
		// It inherits THIS SPEAKER's deadline on the source — not the entity's
		// overall liveness, which is the maximum across speakers. The edge
		// describes the source as this speaker observes it, so it lives exactly
		// as long as that speaker's claim on it: refresh the source and both
		// refresh, go quiet and both lapse together, delete the source and the
		// edge follows within one interval instead of never.
		refs[key] = e.inheritedRef(from, key)
	}
	e.noteSpoke(obs.Producer, e.currentScope())

	var ct model.ChangeType
	if existing, ok := e.getRelation(rel.ID); ok {
		changed, _ := diffAttributes(existing.Attributes, obs.Attributes)
		if len(changed) == 0 {
			return model.Event{}, false, nil
		}
		ct = model.RelationAttributeChanged
	} else {
		ct = model.RelationAdded
	}

	ev := e.relationEvent(ct, rel, obs.EventTime, model.DeleteSourceUnknown, obs.Producer)
	highPriority := rel.Structural && ct == model.RelationAdded
	if err := e.commit(ev, highPriority); err != nil {
		return model.Event{}, false, err
	}
	return ev, true, nil
}

// flushPending retries parked relations: those whose endpoints now resolve are
// committed and removed; those past their TTL are dropped with a warning (never
// silently); the rest stay parked. The caller must hold obsMu.
func (e *Engine) flushPending() {
	if len(e.pending) == 0 {
		return
	}
	now := e.now()
	var kept []pendingRelation
	for i := range e.pending {
		obs := e.pending[i].obs
		// Past the TTL the edge is given up on, even if it would now resolve: a
		// late-arriving endpoint must not resurrect it (the producer's next
		// re-assert re-parks it fresh). Checked before resolving so the outcome
		// no longer depends on whether the triggering observation happens to be
		// the one that completes the endpoints.
		if now.After(e.pending[i].deadline) {
			e.dropPendingRelation(obs)
			continue
		}
		// Commit under the scope that asserted the edge, not the one that happens to
		// be flushing. Restored immediately: the rest of this batch belongs to the
		// flushing scope.
		flushing := e.currentScope()
		e.setCurrentScope(e.pending[i].scope)
		_, _, err := e.observeRelationLocked(obs)
		e.setCurrentScope(flushing)
		switch {
		case err == nil:
			// resolved and committed; drop from the buffer
		case errors.Is(err, errEndpointsCollapsed):
			e.dropPendingRelation(obs) // no arrival can resolve it; stop holding it
		case errors.Is(err, errEndpointMissing):
			kept = append(kept, e.pending[i]) // still waiting for an endpoint
		default:
			kept = append(kept, e.pending[i]) // transient commit error to retry
		}
	}
	e.pending = kept
	e.rebuildPendingHashes()
}

// endpointHash is the identity hash of a relation endpoint — the same hash the
// projection indexes entities by, so a parked edge's endpoint hash equals the
// IdentityHash of the entity that would resolve it.
func endpointHash(ref EndpointRef) string {
	return (model.Entity{Type: ref.Type, Identity: ref.Identity}).IdentityHash()
}

// rebuildPendingHashes recomputes the waited-on endpoint hash set from the parked
// edges. Called whenever e.pending changes (park, flush, sweep) or an alias is
// recorded; the caller must hold obsMu. The hot path (entity observation) only
// reads the set.
func (e *Engine) rebuildPendingHashes() {
	e.pendingHashes = make(map[string]struct{}, 4*len(e.pending))
	for i := range e.pending {
		for _, ref := range []EndpointRef{e.pending[i].obs.From, e.pending[i].obs.To} {
			e.pendingHashes[endpointHash(ref)] = struct{}{}
			// A parked edge may be waiting on the ALIAS value while the entity
			// arrives under the canonical one: index the substituted hash too,
			// so the two meet.
			if sub := e.substituteAliases(ref.Identity); sub != nil {
				e.pendingHashes[(model.Entity{Type: ref.Type, Identity: sub}).IdentityHash()] = struct{}{}
			}
		}
	}
}

// RemoveRelation emits relation.removed for an existing relation between the
// referenced endpoints. If the relation does not exist, no event is emitted.
func (e *Engine) RemoveRelation(obs RelationObservation) (ev model.Event, emitted bool, err error) {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	return e.removeRelationLocked(obs)
}

func (e *Engine) removeRelationLocked(obs RelationObservation) (ev model.Event, emitted bool, err error) {
	from, to, err := e.resolveEndpoints(obs.From, obs.To)
	if err != nil {
		// A missing endpoint means there is nothing to remove: the endpoint's
		// deletion already cascaded the edge away (or the edge never resolved).
		// Removal must be a no-op then, not an error — surfacing it would fail
		// the producer's entire export for an edge that is already gone (#110).
		if errors.Is(err, errEndpointMissing) {
			return model.Event{}, false, nil
		}
		return model.Event{}, false, err
	}
	id := model.ComputeRelationID(obs.Type, from, to)
	// Release this SPEAKER's reference. While any other reference survives the edge
	// stays live and no event is emitted: a speaker that never declared an edge
	// must not be able to retract it by falling silent about it — and that holds
	// between two collection methods of one producer exactly as it holds between
	// two producers. Measured before this key existed: an adjacency protocol
	// losing a link deleted the edge a forwarding table still asserted, which
	// re-created it on its next cycle (#455).
	if refs, ok := e.relRefs[id]; ok {
		releaseSpeaker(refs, obs.Producer, e.currentScope())
		if len(refs) > 0 {
			return model.Event{}, false, nil
		}
		delete(e.relRefs, id)
	}
	existing, ok := e.getRelation(id)
	if !ok {
		return model.Event{}, false, nil
	}
	ev = e.relationEvent(model.RelationRemoved, existing, obs.EventTime, model.DeleteSourceProducer, obs.Producer)
	highPriority := existing.Structural
	if err := e.commit(ev, highPriority); err != nil {
		return model.Event{}, false, err
	}
	return ev, true, nil
}

// relationEvent builds a relation event; source attributes the author of a
// RelationRemoved (producer / liveness_expiry / cascade) and is Unknown on
// non-removal change types.
func (e *Engine) relationEvent(ct model.ChangeType, rel model.Relation, eventTime time.Time, source model.DeleteSource, producer string) model.Event {
	return model.Event{Relation: &model.RelationEvent{
		EventID:       model.NewEventID(),
		ChangeType:    ct,
		Relation:      rel,
		EventTime:     eventTime,
		RecordedAt:    e.now(),
		SchemaVersion: model.SchemaVersion,
		DeleteSource:  source,
		Scope:         e.currentScope(),
		Producer:      producer,
	}}
}

func (e *Engine) resolveEndpoints(from, to EndpointRef) (fromID, toID model.EntityID, err error) {
	var fromSub, toSub bool
	fromID, fromSub = e.resolveEndpoint(from)
	if fromID == "" {
		return "", "", fmt.Errorf("relation from-endpoint not found: type %q: %w", from.Type, errEndpointMissing)
	}
	toID, toSub = e.resolveEndpoint(to)
	if toID == "" {
		return "", "", fmt.Errorf("relation to-endpoint not found: type %q: %w", to.Type, errEndpointMissing)
	}
	// A resolution that used alias substitution and lands both endpoints on the
	// same entity is refused: the alias target of a same_as is its own source,
	// so substituting it would make the edge reflexive and commit "A is the same
	// as A". A reflexive relation whose endpoints both resolved exactly is not
	// concerned.
	if (fromSub || toSub) && fromID == toID {
		return "", "", fmt.Errorf("relation %q: %w", from.Type, errEndpointsCollapsed)
	}
	return fromID, toID, nil
}

func (e *Engine) commit(ev model.Event, highPriority bool) error {
	if st := e.staged; st != nil {
		// Stage the event and its overlay effect; the durable append, the
		// projection apply, and the notify all happen at the batch flush, in
		// that order. In-batch classification sees the staged effects through
		// the overlay-aware read helpers, never through the projection (#108).
		st.events = append(st.events, stagedEvent{ev: ev, hp: highPriority})
		st.apply(ev)
		return nil
	}
	// Unbatched: same contract, degenerate form — durable append first, then
	// apply and notify.
	if err := e.appender.Append(ev); err != nil {
		return fmt.Errorf("appending qualified event: %w", err)
	}
	e.graph.Apply(ev)
	e.notify(ev, highPriority)
	return nil
}

// Batch processes a sequence of observations under a single lock and commits all
// resulting events to the store in one durable batch append (one fsync) instead
// of one per event. The OTLP receiver uses it per export to lift the
// fsync-bound ingestion ceiling. fn receives a Batch whose Observe/Delete methods
// mirror the engine's but run lock-free; do not retain it past the call.
//
// The batch is a staged unit of work: events reach the projection and the
// subscribers only after the durable append succeeds. On a failed flush the
// projection still matches the log and nothing was broadcast, so the producer's
// retry re-classifies every observation against durable state and regenerates
// the lost events (#108). Liveness bookkeeping (refs, relation deadlines, the
// out-of-order buffer) touched by a failed batch is intentionally not rolled
// back: re-observation overwrites it, and Sweep self-heals entries pointing at
// entities or relations that never materialized.
func (e *Engine) Batch(fn func(*Batch)) error {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()

	st := newStaged()
	e.staged = st
	fn(&Batch{e})
	return e.flushStaged(st)
}

// flushStaged clears the staged slot, then durably appends the staged events in
// one batch (one fsync) and applies+notifies them in order. On append failure it
// runs the batch's rollbacks (most recent first) and leaves the projection
// matching the log. The caller must hold obsMu and have installed st as e.staged.
func (e *Engine) flushStaged(st *staged) error {
	e.staged = nil
	if len(st.events) == 0 {
		return nil
	}
	evs := make([]model.Event, len(st.events))
	for i := range st.events {
		evs[i] = st.events[i].ev
	}
	if err := e.appender.Append(evs...); err != nil {
		// Undo side state advanced during the batch, most recent first.
		for i := len(st.rollbacks) - 1; i >= 0; i-- {
			st.rollbacks[i]()
		}
		return fmt.Errorf("flushing batch append: %w", err)
	}
	for i := range st.events {
		e.graph.Apply(st.events[i].ev)
		e.notify(st.events[i].ev, st.events[i].hp)
	}
	return nil
}

// Batch routes observations to the engine with the obsMu already held by Batch.
type Batch struct{ e *Engine }

// OnRollback registers fn to run — in reverse registration order — if the
// batch's durable flush fails. Callers that advance side state during the batch
// (the ingest reconciler's assertion sets) register its undo here, so a failed
// flush restores it and the producer's retry re-derives the same events.
// Dropped on success.
// SetScope names the instrumentation scope of the records about to be routed.
//
// The ingest loop calls it once per ScopeLogs block, before the records inside
// it, so every event those records produce carries the collection method that
// observed it (#394). Carrying it as batch state rather than threading a
// parameter through six routing signatures matches the shape of the data: one
// scope covers a contiguous run of records.
//
// A caller that never calls it leaves the scope empty, which reads as unknown.
func (b *Batch) SetScope(scope string) { b.e.staged.scope = scope }

// currentScope is the scope of the records being routed, or empty outside a
// batch. The staged state exists only for the duration of a batch, so a direct
// read of it is a nil dereference on the single-observation path — which is how
// most of the engine's own tests drive it.
// setCurrentScope overrides the staged scope for one commit. It exists only for
// flushPending, which must attribute a parked edge to the method that asserted
// it rather than to the one that completed its endpoints. Outside a batch there
// is nothing to set and nothing to restore.
func (e *Engine) setCurrentScope(scope string) {
	if e.staged == nil {
		return
	}
	e.staged.scope = scope
}

func (e *Engine) currentScope() string {
	if e.staged == nil {
		return ""
	}
	return e.staged.scope
}

func (b *Batch) OnRollback(fn func()) {
	b.e.staged.rollbacks = append(b.e.staged.rollbacks, fn)
}

// OnRollback on the engine itself is a no-op: outside a batch every commit is
// durable before the observation returns, so there is no flush to roll back.
func (e *Engine) OnRollback(func()) {}

// ObserveEntity mirrors Engine.ObserveEntity within a batch.
func (b *Batch) ObserveEntity(obs EntityObservation) (model.Event, error) {
	return b.e.observeEntityLocked(obs)
}

// DeleteEntity mirrors Engine.DeleteEntity within a batch.
func (b *Batch) DeleteEntity(obs EntityObservation) (model.Event, bool, error) {
	return b.e.deleteEntityLocked(obs)
}

// ObserveRelation mirrors Engine.ObserveRelation within a batch.
func (b *Batch) ObserveRelation(obs RelationObservation) (model.Event, bool, error) {
	return b.e.observeRelationBuffered(obs)
}

// RemoveRelation mirrors Engine.RemoveRelation within a batch.
func (b *Batch) RemoveRelation(obs RelationObservation) (model.Event, bool, error) {
	return b.e.removeRelationLocked(obs)
}

// StaleAssertedRelations mirrors Engine.StaleAssertedRelations within a batch.
func (b *Batch) StaleAssertedRelations(source EndpointRef, producer string, keep []RelationObservation) []RelationObservation {
	return b.e.staleAssertedRelationsLocked(source, producer, keep)
}

// diffAttributes returns the keys whose value differs between old and new (in
// either direction) and whether any of them is a state-flagged key.
func diffAttributes(oldAttrs, newAttrs []model.KeyValue) (changed []string, stateChanged bool) {
	om := canonMap(oldAttrs)
	nm := canonMap(newAttrs)
	for k, nv := range nm {
		if ov, ok := om[k]; !ok || ov != nv {
			changed = append(changed, k)
		}
	}
	for k := range om {
		if _, ok := nm[k]; !ok {
			changed = append(changed, k)
		}
	}
	for _, k := range changed {
		if _, ok := stateKeys[k]; ok {
			stateChanged = true
			break
		}
	}
	return changed, stateChanged
}

func canonMap(kvs []model.KeyValue) map[string]string {
	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[kv.Key] = kv.Value.String()
	}
	return m
}

// livenessSnapshot is the serialized form of the engine's liveness bookkeeping
// (the Memento, #139): producer references with their absolute expiry
// deadlines, and per-relation deadlines. Absolute times mean downtime counts
// against them; the parallel interval maps let RestoreLiveness re-floor lapsed
// deadlines so a restart after long downtime does not mass-delete entities of
// producers that are alive but have not re-exported yet. Blobs written before
// the interval maps existed decode with zero intervals and keep their stored
// deadlines as-is.
type livenessSnapshot struct {
	// The inner key is a speaker (refKey): a producer, and the collection method
	// it spoke through when it named one. Nothing here had to change when the key
	// gained the method, and that is the point of its encoding — a scopeless
	// speaker keys on the producer alone, so a blob written by an earlier build
	// restores byte for byte, and the collection method now survives a restart
	// instead of being rebuilt only when each producer next speaks.
	Refs         map[string]map[string]time.Time     `json:"refs"`
	RefIntervals map[string]map[string]time.Duration `json:"ref_intervals,omitempty"`
	// SpeakerKeys declares that the keys above carry the collection method where a
	// producer named one (refKey). Absent means a blob written before that, where
	// every key is a bare producer and no method was recorded — the keys decode
	// identically, so only this flag tells a legacy reference from one whose
	// producer named no method.
	SpeakerKeys bool `json:"speaker_keys,omitempty"`
	// RelRefs/RelRefIntervals are per-producer edge references, written since
	// edges became reference-counted like entities. RelDeadlines/RelIntervals are
	// the single-reference form that preceded them: still read, so a snapshot
	// written by an earlier build restores as one anonymous producer, and no
	// longer written.
	RelRefs         map[string]map[string]time.Time     `json:"rel_refs,omitempty"`
	RelRefIntervals map[string]map[string]time.Duration `json:"rel_ref_intervals,omitempty"`
	RelDeadlines    map[string]time.Time                `json:"rel_deadlines,omitempty"`
	RelIntervals    map[string]time.Duration            `json:"rel_intervals,omitempty"`
	// LastSpoke records, per speaker (refKey), the exact time that speaker last
	// spoke. The deadlines in the maps above are floored at every restart, so
	// deriving "last spoke" from them after a second restart would land the seed
	// at the first restart's instant; this table is the authoritative record.
	// Absent in a blob written before the field existed, in which case the
	// deadline-derived seed applies.
	LastSpoke map[string]time.Time `json:"last_spoke,omitempty"`
	// HostHistory is the projection's host history, carried here so the host
	// name claims survive a restart; a build without it ignores the field.
	HostHistory json.RawMessage `json:"host_history,omitempty"`
}

// LivenessBlob serializes the current liveness bookkeeping for inclusion in
// the projection snapshot.
func (e *Engine) LivenessBlob() ([]byte, error) {
	e.obsMu.Lock()
	snap := livenessSnapshot{
		SpeakerKeys:     true,
		Refs:            make(map[string]map[string]time.Time, len(e.refs)),
		RefIntervals:    make(map[string]map[string]time.Duration, len(e.refs)),
		RelRefs:         make(map[string]map[string]time.Time, len(e.relRefs)),
		RelRefIntervals: make(map[string]map[string]time.Duration, len(e.relRefs)),
	}
	for id, producers := range e.refs {
		ds := make(map[string]time.Time, len(producers))
		is := make(map[string]time.Duration, len(producers))
		for p, ref := range producers {
			ds[p] = ref.deadline
			is[p] = ref.interval
		}
		snap.Refs[string(id)] = ds
		snap.RefIntervals[string(id)] = is
	}
	for id, producers := range e.relRefs {
		ds := make(map[string]time.Time, len(producers))
		is := make(map[string]time.Duration, len(producers))
		for p, ref := range producers {
			ds[p] = ref.deadline
			is[p] = ref.interval
		}
		snap.RelRefs[string(id)] = ds
		snap.RelRefIntervals[string(id)] = is
	}
	// The lastSpoke table is guarded by freshMu; obsMu is already held, and
	// obsMu-then-freshMu is the established lock order, so taking freshMu here
	// copies the table atomically against a concurrent speaker update.
	e.freshMu.Lock()
	if len(e.lastSpoke) > 0 {
		snap.LastSpoke = make(map[string]time.Time, len(e.lastSpoke))
		for k, ts := range e.lastSpoke {
			snap.LastSpoke[k] = ts
		}
	}
	e.freshMu.Unlock()
	e.obsMu.Unlock()
	hb, herr := e.graph.HostHistoryBlob()
	if herr != nil {
		return nil, fmt.Errorf("marshaling host history: %w", herr)
	}
	snap.HostHistory = hb
	b, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("marshaling liveness snapshot: %w", err)
	}
	return b, nil
}

// RestoreLiveness seeds the liveness bookkeeping from a snapshot blob, called
// once at boot after the projection is restored. Entries pointing at entities
// or relations the snapshot does not contain are harmless: Sweep self-heals
// them. A nil/empty blob (pre-#139 snapshots) is a no-op.
func (e *Engine) RestoreLiveness(blob []byte) error {
	if len(blob) == 0 {
		return nil
	}
	var snap livenessSnapshot
	if err := json.Unmarshal(blob, &snap); err != nil {
		return fmt.Errorf("unmarshaling liveness snapshot: %w", err)
	}
	if err := e.graph.RestoreHostHistory(snap.HostHistory); err != nil {
		// The history only feeds host name claims: a bad section must not
		// cost the liveness bookkeeping that follows.
		e.logger.Warn("ignoring unreadable host history in the liveness snapshot", "err", err)
	}
	now := e.now()
	// The "last spoke" seed must come from the STORED deadline, before the
	// restart floor is applied. Deriving it from the floored refs made every
	// producer appear to have spoken at the instant of the restart, hiding a
	// producer that was already silent before the restart from a
	// "time() - last_seen > threshold" alert for one full threshold after
	// every restart.
	//
	// The stored deadline is only an approximation: after one restart it is the
	// floored value, so the seed it yields lands at the restart instant. A blob
	// carrying LastSpoke overrides the approximation with the exact time each
	// speaker last spoke; a blob without it (an older build) keeps the
	// deadline-derived behavior.
	candidates := make(map[string]time.Time)
	seed := func(p string, stored time.Time, interval time.Duration) {
		if interval <= 0 || stored.IsZero() {
			return
		}
		c := stored.Add(-interval)
		if prev, ok := candidates[p]; !ok || c.After(prev) {
			candidates[p] = c
		}
	}
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	// A blob that does not declare speaker keys recorded no collection method, so
	// each of its bare keys is a reference whose method is unknowable rather than
	// unnamed. Marked, so a retraction from the same producer can release it.
	//
	// The declaration is not the only evidence, and relying on it alone was a
	// defect. A build between the key change and the declaration wrote COMPOSITE
	// keys without saying so, and in such a blob a bare key means "this producer
	// named no method" — not "the format recorded none". Marking those legacy
	// would let a scoped retraction release a reference it never asserted, which
	// is the ADR 0019 violation the fix for the other direction exists to avoid.
	//
	// So a single composite key anywhere in the blob proves the writer knew about
	// methods, and nothing in it is legacy. Found by reading the bench session's
	// upgrade plan: it restores exactly such a blob.
	legacy := !snap.SpeakerKeys && !carriesAnyCompositeKey(snap)
	for id, producers := range snap.Refs {
		ps := make(map[string]liveRef, len(producers))
		for p, deadline := range producers {
			interval := snap.RefIntervals[id][p]
			producer, scope := splitRefKey(p)
			// A refused promise must stay refused across a restart. The bound
			// guarded the live path only, so a blob holding an impossible
			// interval restored it intact: the entity stayed immortal and the
			// resolution block quoted the figure back as a legitimate cadence,
			// with nothing marking it as a defect. The production host that
			// motivated the bound had survived restarts for 56 days.
			// The stored DEADLINE has to fall with the promise, not just the
			// interval: floorDeadline keeps a stored deadline as-is when the
			// interval is zero, so refusing the interval alone left an absolute
			// deadline in the year 2177 — armed, and unreachable.
			kept := e.promise(model.EntityID(id), "", producer, interval)
			if kept == 0 && interval > 0 {
				deadline = time.Time{}
			}
			seed(p, deadline, kept)
			ps[p] = liveRef{deadline: floorDeadline(deadline, kept, now), interval: kept,
				legacy: legacy && scope == ""}
		}
		e.refs[model.EntityID(id)] = ps
	}
	for id, producers := range snap.RelRefs {
		ps := make(map[string]liveRef, len(producers))
		for p, deadline := range producers {
			interval := snap.RelRefIntervals[id][p]
			_, scope := splitRefKey(p)
			seed(p, deadline, interval)
			ps[p] = liveRef{deadline: floorDeadline(deadline, interval, now), interval: interval,
				legacy: legacy && scope == ""}
		}
		e.relRefs[model.RelationID(id)] = ps
	}
	// Pre-reference-counting snapshots carry one deadline per edge with no
	// producer. Restore it as the anonymous producer rather than discard it: the
	// edge keeps its backstop across the upgrade, and the first re-assertion by a
	// named producer adds its own reference alongside. The anonymous key carries
	// no producer label, so it must not seed a "last spoke" entry — that would
	// publish a series with an empty producer.
	for id, deadline := range snap.RelDeadlines {
		if _, ok := e.relRefs[model.RelationID(id)]; ok {
			continue
		}
		interval := snap.RelIntervals[id]
		e.relRefs[model.RelationID(id)] = map[string]liveRef{
			"": {deadline: floorDeadline(deadline, interval, now), interval: interval},
		}
	}
	// The persisted table is exact where the deadlines are only an
	// approximation, so it replaces the derived candidate for every key it
	// carries.
	present := make(map[string]struct{})
	for _, inner := range snap.Refs {
		for key := range inner {
			present[key] = struct{}{}
		}
	}
	for _, inner := range snap.RelRefs {
		for key := range inner {
			present[key] = struct{}{}
		}
	}
	for key, ts := range snap.LastSpoke {
		// Skip entries with a zero timestamp (never spoken).
		if ts.IsZero() {
			continue
		}
		// Skip speakers that no longer have any references in the
		// snapshot: they must not come back to life.
		if _, ok := present[key]; !ok {
			continue
		}
		candidates[key] = ts
	}
	e.reseedSpeakers(candidates)
	return nil
}

// restoreGrace is the time a producer is given to re-export after a restart
// before a restored deadline that is about to fall can expire the entity.
const restoreGrace = 5 * time.Minute

// floorDeadline keeps a restored deadline from expiring entities of producers
// that are alive but have not re-exported since the restart. A deadline that
// lapsed during the downtime is raised to now+interval: after a long outage
// every stored deadline has lapsed, and without it the first sweep would
// mass-delete live entities only for them to be re-created moments later. A
// deadline still in the future is raised to now+min(interval, restoreGrace) if
// it falls sooner than that, and kept otherwise: a restart extends a future
// deadline by at most min(interval, restoreGrace), never a full long interval,
// so the 24 h re-arm per restart is gone. Restarts spaced closer than the
// grace can still extend a deadline each time: that is a crash loop, not a
// schedule. Zero deadlines (explicit-only) and entries without a known
// interval (pre-interval blobs) are returned unchanged.
func floorDeadline(deadline time.Time, interval time.Duration, now time.Time) time.Time {
	if deadline.IsZero() || interval <= 0 {
		return deadline
	}
	if deadline.Before(now) {
		return now.Add(interval)
	}
	if floor := now.Add(min(interval, restoreGrace)); deadline.Before(floor) {
		return floor
	}
	return deadline
}
