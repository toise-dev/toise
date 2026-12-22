// Package registry holds one independent {store, projection, change-engine} stack
// per tenant, so a single Toise process serves multiple tenants with physically
// isolated graphs (ADR 0025, #95). Each tenant's data lives under
// <data-dir>/<tenant>/; stacks are opened lazily on first use and cached, and the
// existing single-stack store/projection/engine are unchanged — multi-tenancy is a
// matter of composition at the server boundary.
package registry

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/toise-dev/toise/internal/annotations"
	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/tenant"
)

// Stack is one tenant's isolated graph: its event store, the in-memory projection
// rebuilt from it, and the change engine that appends to it.
type Stack struct {
	Tenant      string
	Store       *store.Store
	Graph       *projection.Graph
	Engine      *change.Engine
	Annotations *annotations.Store
}

// Limits bounds runtime tenant creation (#115). Tenants whose directory
// already exists always open; the limits apply only to minting new ones.
// A Limits value stored in the registry is immutable from then on: it is
// published and replaced whole, never mutated in place.
type Limits struct {
	// AutoCreate allows a first write to a new tenant id to create its stack.
	// Off, only pre-existing tenants (and the default) are served.
	AutoCreate bool
	// Allowlist, when non-empty, is the only set of new tenant ids that may be
	// created (the default tenant is always allowed).
	Allowlist []string
	// MaxTenants, when > 0, caps the number of open stacks; creation beyond it
	// is refused until tenants are removed.
	MaxTenants int
	// TombstoneCap is the per-tenant projection bound on soft-deleted entities
	// kept for resurrection. 0 means the projection's built-in default. It is
	// applied at stack open because event-log replay evicts tombstones beyond
	// the cap.
	TombstoneCap int
}

func (l Limits) allows(id string, open int) error {
	if id == tenant.Default {
		return nil
	}
	if !l.AutoCreate {
		return fmt.Errorf("%w: %q does not exist and tenant auto-creation is disabled", tenant.ErrNotAllowed, id)
	}
	if len(l.Allowlist) > 0 {
		found := false
		for _, a := range l.Allowlist {
			if a == id {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: %q is not on the tenant allowlist", tenant.ErrNotAllowed, id)
		}
	}
	if l.MaxTenants > 0 && open >= l.MaxTenants {
		return fmt.Errorf("%w: tenant cap (%d) reached", tenant.ErrNotAllowed, l.MaxTenants)
	}
	return nil
}

// defaultWritable reports whether ingest may write to the default tenant: always
// with no allowlist (zero-config), and only when "default" is listed otherwise.
func (l Limits) defaultWritable() bool {
	if len(l.Allowlist) == 0 {
		return true
	}
	for _, a := range l.Allowlist {
		if a == tenant.Default {
			return true
		}
	}
	return false
}

// Registry lazily opens and caches one Stack per tenant under a shared data dir.
// It is safe for concurrent use.
type Registry struct {
	dataDir  string
	storeCfg store.Config
	relBuf   time.Duration
	// resGrace overrides the projection's resurrection grace window when non-zero
	// (negative disables the time bound); zero keeps the built-in default (#344).
	// Set once via SetResurrectionGrace before serving; it applies to stacks
	// already open and to every stack opened after.
	resGrace time.Duration
	// promiseReporter is called when a tenant engine refuses an implausible
	// liveness interval. Set once via SetPromiseReporter before serving; it
	// applies to every stack opened after. A refusal is already logged, and a
	// WARN line wakes nobody — this is what makes it alertable.
	promiseReporter func(tenantID, producer, entityType string, declared time.Duration)
	// discardReporter is called when a tenant engine gives up on an edge whose
	// endpoint never arrived. Set once via SetDiscardReporter before serving.
	discardReporter func(tenantID, relationType, fromType, toType string)
	// aliasConflictReporter is called when two speakers claim one alias value
	// for different canonical values, so neither resolves.
	aliasConflictReporter func(tenantID, attributeKey, aliasValue string)
	// limits holds the current immutable Limits value; readers load it once
	// per decision and writers swap the whole pointer, so no request ever
	// observes a half-updated policy.
	limits atomic.Pointer[Limits]
	// policyMu serializes load-modify-store updates of limits.
	policyMu sync.Mutex
	logger   *slog.Logger
	// now is the clock each tenant engine uses (liveness floor at boot, Sweep).
	// time.Now in production; injectable so tests drive deadlines deterministically
	// instead of racing the wall clock.
	now func() time.Time

	// quarantined lists tenants whose store failed to open at boot; set once
	// during Open, read-only afterwards.
	quarantined []string

	mu      sync.Mutex
	stacks  map[string]*Stack
	opening map[string]*inflight
}

// currentLimits returns the currently published Limits, or the zero value if
// none has been stored yet.
func (r *Registry) currentLimits() Limits {
	if l := r.limits.Load(); l != nil {
		return *l
	}
	return Limits{}
}

// SetTenantPolicy replaces the allowlist and the open-tenant cap atomically. Tenants already open are untouched; the other Limits fields (AutoCreate, TombstoneCap) keep their current values.
func (r *Registry) SetTenantPolicy(allowlist []string, maxTenants int) {
	cp := make([]string, len(allowlist))
	copy(cp, allowlist)
	r.policyMu.Lock()
	defer r.policyMu.Unlock()
	next := r.currentLimits()
	next.Allowlist = cp
	next.MaxTenants = maxTenants
	r.limits.Store(&next)
}

// inflight is a singleflight slot: the first caller opens the stack outside the
// registry mutex, later callers wait on done.
type inflight struct {
	done chan struct{}
	s    *Stack
	err  error
}

// Open creates a registry over dataDir. It first migrates a legacy single-tenant
// data dir (a Pebble store written directly under dataDir by an older single-graph
// build) into dataDir/<default>/, then opens every existing tenant subdirectory
// plus the default tenant — so the liveness sweep, compaction and metrics cover
// persisted tenants from boot rather than only after a tenant's first request.
func Open(dataDir string, storeCfg store.Config, relBuf time.Duration, logger *slog.Logger) (*Registry, error) {
	return OpenWithLimits(dataDir, storeCfg, relBuf, Limits{AutoCreate: true}, logger)
}

// SetResurrectionGrace overrides the resurrection grace window (#344): how long
// a deleted entity's identity keeps its logical id if the producer returns.
// Zero keeps the projection's built-in default; negative disables the time
// bound. It applies to every stack already open — boot opens persisted tenants
// eagerly, so calling this right after Open still covers them — and to every
// stack opened later. Call it before serving; a mid-flight change only affects
// deadlines armed from then on, which is fine for a startup knob and not a
// correctness issue for anything else.
// SetDiscardReporter installs the callback a tenant engine calls when it gives
// up on an edge whose endpoint never arrived. It applies to every stack already
// open AND to every stack opened later, like SetResurrectionGrace.
//
// Both halves are load-bearing. These setters once carried the sentence "it
// applies to every stack opened afterwards, which in practice is all of them,
// since tenants open lazily on first use" — true when they were written, false
// since boot started opening persisted tenants eagerly, and the inversion is
// total: the stacks that miss the reporter are precisely the ones with data, so
// a production instance, where every tenant exists at boot, reported nothing at
// all while the WARN lines piled up (#525).
func (r *Registry) SetDiscardReporter(fn func(tenantID, relationType, fromType, toType string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.discardReporter = fn
	for id, st := range r.stacks {
		st.Engine.SetDiscardReporter(r.discardFor(id))
	}
}

// SetIdentityAliasConflictReporter wires the conflict reporter into every open
// stack and every stack opened later. Without it the refusal is correct and
// silent: a reader sees an adjacency that never came back and has nothing to
// consult.
func (r *Registry) SetIdentityAliasConflictReporter(fn func(tenantID, attributeKey, aliasValue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.aliasConflictReporter = fn
	for id, st := range r.stacks {
		st.Engine.SetIdentityAliasConflictReporter(r.aliasConflictFor(id))
	}
}

// SetPromiseReporter installs the callback a tenant engine calls when it
// refuses an implausible liveness interval, with the same reach as
// SetDiscardReporter and for the same reason.
func (r *Registry) SetPromiseReporter(fn func(tenantID, producer, entityType string, declared time.Duration)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.promiseReporter = fn
	for id, st := range r.stacks {
		st.Engine.SetPromiseReporter(r.promiseFor(id))
	}
}

// discardFor binds the registry-level reporter to one tenant. The engine stays
// blind to the tenant — it serves a single stack and holds no handle on which —
// so the id is captured here, in the closure. The field is read without r.mu
// because stack opening runs outside the mutex; that is only safe under the
// setter contract (reporters installed before serving, never changed after).
func (r *Registry) discardFor(id string) func(relationType, fromType, toType string) {
	fn := r.discardReporter
	if fn == nil {
		return nil
	}
	return func(relationType, fromType, toType string) {
		fn(id, relationType, fromType, toType)
	}
}

// promiseFor is discardFor for refused liveness intervals.
func (r *Registry) promiseFor(id string) func(producer, entityType string, declared time.Duration) {
	fn := r.promiseReporter
	if fn == nil {
		return nil
	}
	return func(producer, entityType string, declared time.Duration) {
		fn(id, producer, entityType, declared)
	}
}

// aliasConflictFor is discardFor for refused identity equivalences.
func (r *Registry) aliasConflictFor(id string) func(attributeKey, aliasValue string) {
	fn := r.aliasConflictReporter
	if fn == nil {
		return nil
	}
	return func(attributeKey, aliasValue string) {
		fn(id, attributeKey, aliasValue)
	}
}

func (r *Registry) SetResurrectionGrace(d time.Duration) {
	if d == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resGrace = d
	for _, st := range r.stacks {
		st.Graph.SetTombstoneTTL(d)
	}
}

// OpenWithLimits is Open with runtime tenant-creation bounds (#115).
func OpenWithLimits(dataDir string, storeCfg store.Config, relBuf time.Duration, limits Limits, logger *slog.Logger) (*Registry, error) {
	return openWithClock(dataDir, storeCfg, relBuf, limits, logger, time.Now)
}

// openWithClock is OpenWithLimits with an injectable clock — the test seam for
// liveness/boot-grace behavior, which is otherwise wall-clock-dependent.
// Production always passes time.Now.
func openWithClock(dataDir string, storeCfg store.Config, relBuf time.Duration, limits Limits, logger *slog.Logger, now func() time.Time) (*Registry, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("creating data dir %s: %w", dataDir, err)
	}
	if err := migrateLegacy(dataDir, logger); err != nil {
		return nil, err
	}
	limitsCopy := limits
	r := &Registry{dataDir: dataDir, storeCfg: storeCfg, relBuf: relBuf, logger: logger, now: now,
		stacks: make(map[string]*Stack), opening: make(map[string]*inflight)}
	r.limits.Store(&limitsCopy)

	// Boot opens what already exists (plus the default) regardless of limits:
	// the limits bound runtime minting, never previously persisted tenants.
	existing, skipped, err := tenantDirs(dataDir)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		// A directory that does not sanitize as a tenant id is never opened —
		// an ops accident (a hidden or renamed store) would otherwise vanish
		// silently from the registry forever (#144).
		logger.Warn("skipping non-tenant directories in the data dir", "data_dir", dataDir, "skipped", skipped)
	}
	for _, id := range existing {
		if _, err := r.ensure(id, false); err != nil {
			// Quarantine, do not abort: one tenant's unreadable store (corrupt
			// snapshot's own log, half-written pebble, bad perms) must not take
			// the whole multi-tenant process down with it. Warn, skip, count, and
			// keep its directory on disk for manual recovery; the healthy tenants
			// still come up. The default tenant below is the one exception.
			logger.Warn("quarantining tenant: its store failed to open at boot (left on disk for recovery)",
				"tenant", id, "err", err)
			r.quarantined = append(r.quarantined, id)
			continue
		}
	}
	// A default stack always exists, so a single-tenant deployment that never sets
	// X-Scope-OrgID behaves exactly as a single-graph build did. Its failure is
	// fatal — there is no degraded mode without it.
	if _, err := r.ensure(tenant.Default, false); err != nil {
		_ = r.Close()
		return nil, err
	}
	return r, nil
}

// Quarantined returns the ids of tenants whose store failed to open at boot and
// were skipped rather than aborting the process. Their directories are left on
// disk for recovery. Stable after Open returns.
func (r *Registry) Quarantined() []string {
	out := make([]string, len(r.quarantined))
	copy(out, r.quarantined)
	return out
}

// TenantStore pairs a tenant id with its event store, for the read-only path.
type TenantStore struct {
	Tenant string
	Store  *store.Store
}

// OpenExisting opens, read-only, the event store of every tenant already
// persisted under dataDir — the no-mint counterpart to Open, for offline
// tooling such as the checkpoint subcommand. The registry is the only place
// that mints tenant stores, so the guarantee that this path creates nothing
// lives here too: a missing data dir, an unmigrated legacy layout, or a dir
// holding no tenant stores are errors rather than an empty registry, and
// each store is opened with store.OpenReadOnly so even the format stamp is
// skipped. Callers own closing the returned stores.
func OpenExisting(dataDir string, storeCfg store.Config, logger *slog.Logger) ([]TenantStore, error) {
	return openExistingStores(dataDir, storeCfg, logger, true)
}

// OpenExistingWritable is OpenExisting but opens the stores read-write, for cold
// maintenance tools that must mutate them (the drop-snapshot subcommand). Same
// lock semantics: run with the server stopped, as a running server holds the
// pebble lock and the open fails cleanly.
func OpenExistingWritable(dataDir string, storeCfg store.Config, logger *slog.Logger) ([]TenantStore, error) {
	return openExistingStores(dataDir, storeCfg, logger, false)
}

func openExistingStores(dataDir string, storeCfg store.Config, logger *slog.Logger, readOnly bool) ([]TenantStore, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if _, err := os.Stat(dataDir); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("data dir %s does not exist", dataDir)
		}
		return nil, fmt.Errorf("checking data dir %s: %w", dataDir, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, legacyMarker)); err == nil {
		return nil, fmt.Errorf("data dir %s holds a legacy single-tenant store: start toise-server against it once to migrate to the per-tenant layout", dataDir)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("checking for legacy data layout: %w", err)
	}
	existing, skipped, err := tenantDirs(dataDir)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		logger.Warn("skipping non-tenant directories in the data dir", "data_dir", dataDir, "skipped", skipped)
	}
	if len(existing) == 0 {
		return nil, fmt.Errorf("no tenant stores found in %s", dataDir)
	}
	open := store.OpenReadOnly
	if !readOnly {
		open = store.Open
	}
	out := make([]TenantStore, 0, len(existing))
	for _, id := range existing {
		st, oerr := open(filepath.Join(dataDir, id), storeCfg)
		if oerr != nil {
			for _, ts := range out {
				_ = ts.Store.Close()
			}
			return nil, fmt.Errorf("opening event log for tenant %q (is toise-server still running?): %w", id, oerr)
		}
		out = append(out, TenantStore{Tenant: id, Store: st})
	}
	return out, nil
}

// For returns the stack for a (raw) tenant id, opening and caching it on first
// use. The id is sanitized to a safe single path segment; an id that cannot be
// sanitized is rejected rather than silently coerced. Creating a NEW tenant is
// subject to the registry's Limits; a tenant whose directory already exists
// (e.g. restored from a backup after boot) always opens.
func (r *Registry) For(rawTenant string) (*Stack, error) {
	id, ok := tenant.Sanitize(rawTenant)
	if !ok {
		return nil, fmt.Errorf("invalid tenant id %q", rawTenant)
	}
	// A tenant whose directory already exists always opens (e.g. restored from a
	// backup after boot); only a brand-new mint is subject to Limits. This stat
	// is advisory: the cap is enforced atomically inside ensure, together with
	// the singleflight-slot insert, so concurrent distinct-id mints cannot both
	// pass the check and overshoot max_tenants.
	minting := false
	if _, derr := os.Stat(filepath.Join(r.dataDir, id)); derr != nil {
		minting = true
	}
	return r.ensure(id, minting)
}

// ForWrite is For for the ingest path. It refuses the default tenant with
// tenant.ErrNotAllowed when a non-empty allowlist does not list it; every other
// tenant follows For unchanged.
func (r *Registry) ForWrite(rawTenant string) (*Stack, error) {
	id, ok := tenant.Sanitize(rawTenant)
	if !ok {
		return nil, fmt.Errorf("invalid tenant id %q", rawTenant)
	}
	if id == tenant.Default && !r.currentLimits().defaultWritable() {
		return nil, fmt.Errorf("%w: %q is not on the tenant allowlist", tenant.ErrNotAllowed, id)
	}
	return r.For(rawTenant)
}

// DefaultWritable reports whether ingest may write to the default tenant.
func (r *Registry) DefaultWritable() bool {
	return r.currentLimits().defaultWritable()
}

// Peek returns the stack only if it is already open. Query surfaces use it so
// reading an unknown tenant can never mint one (#115): before this, a GET with
// a ghost X-Scope-OrgID lazily created a store directory.
func (r *Registry) Peek(rawTenant string) (*Stack, bool) {
	id, ok := tenant.Sanitize(rawTenant)
	if !ok {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.stacks[id]
	return s, ok
}

// ensure opens and caches id's stack, applying Limits only when minting is true
// (a brand-new tenant); the boot and already-exists paths pass false. The cap
// check runs in the same critical section as the singleflight-slot insert, so
// it is atomic against concurrent distinct-id mints. The pebble open itself runs
// OUTSIDE the registry mutex — opening one tenant must not block every other
// tenant's requests (#115) — with a slot so concurrent callers open it once.
func (r *Registry) ensure(id string, minting bool) (*Stack, error) {
	r.mu.Lock()
	if s, ok := r.stacks[id]; ok {
		r.mu.Unlock()
		return s, nil
	}
	if fl, ok := r.opening[id]; ok {
		r.mu.Unlock()
		<-fl.done
		return fl.s, fl.err
	}
	if minting {
		// Load once inside the critical section so the check and the slot
		// insert see one coherent policy snapshot.
		l := r.currentLimits()
		if lerr := l.allows(id, len(r.stacks)+len(r.opening)); lerr != nil {
			r.mu.Unlock()
			return nil, lerr
		}
	}
	fl := &inflight{done: make(chan struct{})}
	r.opening[id] = fl
	r.mu.Unlock()

	s, err := r.openStack(id)

	r.mu.Lock()
	if err == nil {
		r.stacks[id] = s
	}
	delete(r.opening, id)
	r.mu.Unlock()
	fl.s, fl.err = s, err
	close(fl.done)
	return s, err
}

// TenantCount returns how many tenant stacks are currently open — a cheap
// locked read for the open-tenants gauge (capacity planning against max_tenants).
func (r *Registry) TenantCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.stacks)
}

// Stacks returns the currently-open stacks, sorted by tenant id, for the
// background goroutines (sweep, compaction, snapshot) and aggregate metrics.
func (r *Registry) Stacks() []*Stack {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Stack, 0, len(r.stacks))
	for _, s := range r.stacks {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tenant < out[j].Tenant })
	return out
}

// Close closes every open stack's store, returning the first error.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var firstErr error
	for _, s := range r.stacks {
		if err := s.Store.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		if s.Annotations != nil {
			if err := s.Annotations.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// producerWarmTimeout bounds the clone-check read at startup: it runs before
// the server listens, and an incomplete window is declared, not fatal.
const producerWarmTimeout = 10 * time.Second

// openStack opens one tenant's store, rebuilds its projection from the snapshot
// plus the event tail, and wires the change engine — the same sequence a
// single-stack build runs, scoped to <data-dir>/<id>/.
func (r *Registry) openStack(id string) (*Stack, error) {
	dir := filepath.Join(r.dataDir, id)
	st, err := store.Open(dir, r.storeCfg)
	if err != nil {
		return nil, fmt.Errorf("opening event log for tenant %q: %w", id, err)
	}
	graph := projection.NewWithTombstoneCap(r.currentLimits().TombstoneCap)
	if r.resGrace != 0 {
		graph.SetTombstoneTTL(r.resGrace)
	}
	restoredFrom := uint64(0)
	var liveness []byte
	if seq, snapEvents, blob, ok, rerr := st.ReadSnapshot(); rerr != nil {
		// A corrupt/unreadable snapshot must not block boot: the log is the
		// source of truth, so fall back to a full replay from the start instead
		// of failing. Clear it with `toise-server drop-snapshot` to stop the
		// warning and let a fresh snapshot be written.
		r.logger.Warn("ignoring unreadable projection snapshot; falling back to full replay",
			"tenant", id, "err", rerr)
	} else if ok {
		for i := range snapEvents {
			graph.Apply(snapEvents[i])
		}
		restoredFrom = seq
		liveness = blob
	}
	if err := st.ScanFrom(restoredFrom, func(_ uint64, ev model.Event) error {
		graph.Apply(ev)
		return nil
	}); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("replaying event tail for tenant %q: %w", id, err)
	}
	warmCtx, cancelWarm := context.WithTimeout(context.Background(), producerWarmTimeout)
	warmErr := graph.WarmProducerWindow(warmCtx, st)
	cancelWarm()
	if warmErr != nil {
		r.logger.Warn("reading the producer window failed; the clone check starts from live ingestion only", "tenant", id, "err", warmErr)
	} else {
		c := graph.ProducerHostClaims()
		r.logger.Info("producer claims rebuilt from the log", "tenant", id, "heard", c.Heard, "complete", c.Complete)
	}
	clock := r.now
	if clock == nil {
		clock = time.Now
	}
	engine := change.New(graph, st,
		change.WithClock(clock),
		change.WithLogger(r.logger.With("tenant", id)),
		change.WithRelationBuffer(r.relBuf),
		change.WithPromiseReporter(r.promiseFor(id)),
		change.WithDiscardReporter(r.discardFor(id)),
		change.WithIdentityAliasConflictReporter(r.aliasConflictFor(id)))
	// Restore the liveness Memento (#139): absolute deadlines, so a producer
	// that died during the downtime is swept on the first tick after boot.
	if err := engine.RestoreLiveness(liveness); err != nil {
		// A corrupt liveness section must not block boot: the projection is
		// intact, only the backstop re-arms lazily on the next observations.
		r.logger.Warn("ignoring unreadable liveness snapshot section", "tenant", id, "err", err)
	}
	// Annotations live in a per-tenant Pebble sidecar inside the tenant dir,
	// separate from the event log: never replayed, never in the projection (0.7.0).
	annStore, aerr := annotations.Open(filepath.Join(dir, "annotations"))
	if aerr != nil {
		_ = st.Close()
		return nil, fmt.Errorf("opening annotations for tenant %q: %w", id, aerr)
	}
	r.logger.Info("tenant stack ready", "tenant", id,
		"entities", graph.EntityCount(), "relations", graph.RelationCount(),
		"from_snapshot_seq", restoredFrom)
	return &Stack{Tenant: id, Store: st, Graph: graph, Engine: engine, Annotations: annStore}, nil
}

// tenantDirs lists the tenant subdirectories under dataDir — directories whose
// name is already a valid, canonical tenant id. Hidden dirs and anything else are
// skipped.
func tenantDirs(dataDir string) (valid, skipped []string, err error) {
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return nil, nil, fmt.Errorf("listing data dir %s: %w", dataDir, err)
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if id, ok := tenant.Sanitize(e.Name()); ok && id == e.Name() {
			out = append(out, e.Name())
		} else {
			skipped = append(skipped, e.Name())
		}
	}
	return out, skipped, nil
}

// legacyMarker is the file Pebble keeps at the root of a store directory; its
// presence directly under dataDir means an older single-tenant build wrote the
// graph there, so we relocate the whole store under the default tenant.
const legacyMarker = "CURRENT"

func migrateLegacy(dataDir string, logger *slog.Logger) error {
	if _, err := os.Stat(filepath.Join(dataDir, legacyMarker)); err != nil {
		if os.IsNotExist(err) {
			return nil // fresh, or already a per-tenant layout
		}
		return fmt.Errorf("checking for legacy data layout: %w", err)
	}
	dst := filepath.Join(dataDir, tenant.Default)
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("cannot migrate legacy data dir: %s already exists alongside a root Pebble store", dst)
	}
	// Move every root entry into a staging dir, then rename it to default in one
	// step — so the freshly-created default is never moved into itself, and a crash
	// mid-move leaves either the old layout or the staging dir, never a half-move.
	tmp, err := os.MkdirTemp(dataDir, ".migrate-")
	if err != nil {
		return fmt.Errorf("creating migration staging dir: %w", err)
	}
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("listing data dir for migration: %w", err)
	}
	for _, e := range ents {
		if e.Name() == filepath.Base(tmp) {
			continue
		}
		if err := os.Rename(filepath.Join(dataDir, e.Name()), filepath.Join(tmp, e.Name())); err != nil {
			return fmt.Errorf("relocating %s during migration: %w", e.Name(), err)
		}
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("finalizing migration to %s: %w", dst, err)
	}
	logger.Info("migrated legacy single-tenant data dir to default tenant", "data_dir", dataDir, "tenant", tenant.Default)
	return nil
}
