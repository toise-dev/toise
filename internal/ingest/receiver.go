package ingest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	// Register the gzip decompressor so the server can accept gzip-encoded
	// OTLP exports. gRPC-Go does not install it by default, yet gzip is the
	// OTel ecosystem default (the OTel SDK and senhub-agent compress with it):
	// without this, gzip'd exports fail at the transport with "Decompressor is
	// not installed" before reaching the handler — a silent drop on the wire.
	_ "google.golang.org/grpc/encoding/gzip"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/tenant"
	"github.com/toise-dev/toise/pkg/emit/wire"
)

// Receiver is an OTLP/gRPC logs server that routes entity events to the change
// engine.
type Receiver struct {
	srv    *grpc.Server
	logs   *logsServer
	logger *slog.Logger
}

// NewReceiver builds a receiver routing every record to e (single tenant). A nil
// logger uses slog.Default. It is shorthand for NewRoutedReceiver with a constant
// engine and no metrics.
func NewReceiver(e *change.Engine, logger *slog.Logger, opts ...grpc.ServerOption) *Receiver {
	return NewRoutedReceiver(func(string) (*change.Engine, error) { return e, nil }, nil, nil, false, logger, opts...)
}

// NewRoutedReceiver builds a receiver that resolves the change engine per tenant.
// engineFor maps a (sanitized) tenant id to its engine; the tenant is read from
// the X-Scope-OrgID gRPC metadata and may be overridden per ResourceLogs by a
// tenant.id resource attribute (ADR 0025, #95). authorize, when non-nil, is
// consulted for every RESOLVED tenant id — including the per-ResourceLogs
// override, which a gRPC interceptor cannot see (#104). m carries the hot-path
// ingest counters (nil counts nothing). A nil logger uses slog.Default.
func NewRoutedReceiver(engineFor func(tenantID string) (*change.Engine, error), authorize func(ctx context.Context, tenantID string) bool, m *Metrics, acceptUnknownTypes bool, logger *slog.Logger, opts ...grpc.ServerOption) *Receiver {
	if logger == nil {
		logger = slog.Default()
	}
	srv := grpc.NewServer(opts...)
	ls := &logsServer{engineFor: engineFor, authorize: authorize, metrics: m, acceptUnknown: acceptUnknownTypes, logger: logger, reconcilers: make(map[string]*embeddedReconciler), conflicts: make(map[string]*conflictDetector), hostClaims: make(map[string]*conflictDetector), nameClaims: make(map[string]*conflictDetector), nameHistory: make(map[string]*conflictDetector)}
	// Default tenant resolution = the X-Scope-OrgID metadata, never locked (the
	// per-ResourceLogs tenant.id override applies). derive-only swaps this via
	// SetTenantResolver (ADR 0028).
	ls.resolveTenant = func(ctx context.Context) (string, bool, bool) {
		id, ok := tenant.FromGRPC(ctx)
		return id, false, ok
	}
	plogotlp.RegisterGRPCServer(srv, ls)
	return &Receiver{srv: srv, logs: ls, logger: logger}
}

// SetTenantResolver overrides how each Export resolves its base tenant. The
// resolver returns (tenantID, locked, ok); when locked, the per-ResourceLogs
// tenant.id override is ignored — used by derive-only so a scoped token's tenant
// cannot be overridden by a client-supplied resource attribute (ADR 0028). Set
// before serving.
func (r *Receiver) SetTenantResolver(fn func(ctx context.Context) (string, bool, bool)) {
	if fn != nil {
		r.logs.resolveTenant = fn
	}
}

// ConflictsFor returns the conflict detector for the given tenant. It is the
// narrow read surface the MCP layer uses; nothing is written to the event log.
func (r *Receiver) ConflictsFor(tenantID string) interface {
	ConflictingHosts(producer string) []string
} {
	return r.logs.conflictsFor(tenantID)
}

// HostClaims is the read surface over the two host identity claims of one
// tenant: the agents reporting a host.id, and the host.id values reporting a
// host name. Each lookup answers only when the identity is claimed twice.
type HostClaims struct {
	byID, byName, history *conflictDetector
}

// AgentsOf returns the producers reporting hostID within the conflict window,
// or nil when fewer than two do.
func (c HostClaims) AgentsOf(hostID string) []string {
	return c.byID.ConflictingHosts(hostID)
}

// HostIDsNamed returns the host.id values reporting a name that reduces to the
// same key as name within the conflict window, or nil when fewer than two do.
func (c HostClaims) HostIDsNamed(name string) []string {
	key := hostNameKey(name)
	if key == "" {
		return nil
	}
	return c.byName.ConflictingHosts(key)
}

// FormerHostIDsOf returns the host.id values a name reported under before
// hostID replaced them within replacementWindow: hostID is the one reporting
// now, it appeared after them, and they are silent. Nil otherwise, and always
// nil for the former identities themselves.
func (c HostClaims) FormerHostIDsOf(name, hostID string) []string {
	key := hostNameKey(name)
	if key == "" {
		return nil
	}
	current, former, ok := c.history.Replacement(key, conflictWindow)
	if !ok || current != hostID {
		return nil
	}
	return former
}

// IdentityConflictCounts returns, per tenant and reason, how many identities
// are claimed twice right now.
func (r *Receiver) IdentityConflictCounts() map[string]map[string]int {
	return r.logs.identityConflictCounts()
}

// HostClaimsFor returns the host identity claims of one tenant.
func (r *Receiver) HostClaimsFor(tenantID string) HostClaims {
	return HostClaims{byID: r.logs.detectorFor(r.logs.hostClaims, tenantID), byName: r.logs.detectorFor(r.logs.nameClaims, tenantID), history: r.logs.historyFor(tenantID)}
}

// Serve accepts connections on lis until Stop is called. It blocks.
func (r *Receiver) Serve(lis net.Listener) error {
	r.logger.Info("otlp receiver listening", "addr", lis.Addr().String())
	if err := r.srv.Serve(lis); err != nil {
		return fmt.Errorf("serving otlp: %w", err)
	}
	return nil
}

// Stop gracefully stops the server.
func (r *Receiver) Stop() { r.srv.GracefulStop() }

// logsServer implements the OTLP logs service.
type logsServer struct {
	plogotlp.UnimplementedGRPCServer
	engineFor func(tenantID string) (*change.Engine, error)
	authorize func(ctx context.Context, tenantID string) bool
	metrics   *Metrics
	// acceptUnknown relaxes the vocabulary check at the boundary (#141):
	// unknown entity types pass shape validation and are counted, not rejected.
	acceptUnknown bool
	logger        *slog.Logger
	// resolveTenant returns the base tenant for an Export, plus whether it is
	// locked (the per-ResourceLogs tenant.id override must then be ignored).
	// Defaults to tenant.FromGRPC (not locked); derive-only swaps it (ADR 0028).
	resolveTenant func(ctx context.Context) (string, bool, bool)

	// reconcilers holds the embedded-relationship state per tenant. It must be
	// per-tenant: two tenants may assert the same source entity key, and a shared
	// reconciler would let one tenant's re-emit remove the other's relations.
	mu          sync.Mutex
	reconcilers map[string]*embeddedReconciler
	conflicts   map[string]*conflictDetector
	hostClaims  map[string]*conflictDetector // host.id -> producers
	nameClaims  map[string]*conflictDetector // host name key -> host.id values
	nameHistory map[string]*conflictDetector // host name key -> host.id values, over replacementWindow
}

func (s *logsServer) reconcilerFor(tenantID string) *embeddedReconciler {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reconcilers[tenantID]
	if !ok {
		r = newEmbeddedReconciler()
		s.reconcilers[tenantID] = r
	}
	return r
}

func (s *logsServer) conflictsFor(tenantID string) *conflictDetector {
	return s.detectorFor(s.conflicts, tenantID)
}

func (s *logsServer) detectorFor(m map[string]*conflictDetector, tenantID string) *conflictDetector {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := m[tenantID]
	if !ok {
		c = newConflictDetector()
		m[tenantID] = c
	}
	return c
}

func (s *logsServer) historyFor(tenantID string) *conflictDetector {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.nameHistory[tenantID]
	if !ok {
		c = newConflictDetectorWindow(replacementWindow)
		s.nameHistory[tenantID] = c
	}
	return c
}

// identityConflictCounts returns, per tenant and reason, how many identities
// are claimed twice right now: agent keys under several host.id, host.id under
// several agents, names under several live host.id, and names that took a new
// host.id within replacementWindow after the old one went silent.
func (s *logsServer) identityConflictCounts() map[string]map[string]int {
	s.mu.Lock()
	tenants := make(map[string]struct{})
	for _, m := range []map[string]*conflictDetector{s.conflicts, s.hostClaims, s.nameClaims, s.nameHistory} {
		for t := range m {
			tenants[t] = struct{}{}
		}
	}
	s.mu.Unlock()
	out := make(map[string]map[string]int, len(tenants))
	for t := range tenants {
		out[t] = map[string]int{
			conflictReasonSharedInstanceID: len(s.conflictsFor(t).Claimed()),
			conflictReasonSharedHostID:     len(s.detectorFor(s.hostClaims, t).Claimed()),
			conflictReasonSharedHostName:   len(s.detectorFor(s.nameClaims, t).Claimed()),
			conflictReasonReplacedHostID:   len(s.historyFor(t).Replaced(conflictWindow)),
		}
	}
	return out
}

// Export ingests a batch of OTLP logs, routing entity-event LogRecords to the
// per-tenant change engine and ignoring the rest. The tenant comes from the
// request's X-Scope-OrgID metadata and may be overridden per ResourceLogs by a
// tenant.id resource attribute (so one OTLP stream can carry several tenants).
func (s *logsServer) Export(ctx context.Context, req plogotlp.ExportRequest) (resp plogotlp.ExportResponse, err error) {
	defer func() { s.metrics.export(err == nil) }()
	ld := req.Logs()
	var handled, skipped, rejected int
	var rejectMsg, rejectTenant string
	// refuseErr retains the first ResourceLogs-level tenant policy refusal so
	// an export where every producer is refused can return today's status.
	// rejected already includes refused records so a partially accepted export
	// reports them through OTLP partial success without a retry.
	var refuseErr error
	var refusedRLs int
	// Inert beliefs are counted per export and reported on ONE warning line, the
	// same shape as rejections: a line per export that had any, with no
	// deduplication across exports. That choice was paid for — a rejection line
	// read as absent over 48 h turned out to be a log that did not reach back
	// that far, so a once-per-process line would have hidden a weekly defect.
	var inert int
	var inertMsg, inertProducer, inertTenant string
	var dropped []string
	// Per-tenant tallies: one OTLP stream can carry several tenants, so an
	// export-wide total would attribute one tenant's rejections to another.
	type tenantCounts struct{ handled, skipped, rejected, dropped int }
	perTenant := map[string]*tenantCounts{}

	// An invalid X-Scope-OrgID is rejected rather than silently folded into the
	// default tenant — a tenant id that cannot be honored is a caller error.
	// tenantLocked (derive-only, ADR 0028) means the tenant was derived from a
	// scoped token; the per-ResourceLogs tenant.id override is then ignored, so
	// the override cannot be used to write into another tenant.
	baseTenant, tenantLocked, ok := s.resolveTenant(ctx)
	if !ok {
		// Permanent caller error: InvalidArgument tells a spec-compliant
		// exporter not to retry (#111).
		s.metrics.tenantRejected()
		return plogotlp.NewExportResponse(), status.Errorf(codes.InvalidArgument, "invalid %s metadata", tenant.HeaderOrgID)
	}

	// Each ResourceLogs (one producer) is ingested as a single batch so its events
	// commit with one durable append (one fsync) instead of one per record.
	rls := ld.ResourceLogs()
	// refuse records a tenant-policy refusal of ResourceLogs i: its records are
	// reported through partial success instead of failing the export, because one
	// refused producer must not cost the others their data, and partial success
	// is not retried. The first refusal is kept for the all-refused case.
	refuse := func(i int, refusal error, who string) {
		sls := rls.At(i).ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			rejected += sls.At(j).LogRecords().Len()
		}
		refusedRLs++
		s.metrics.tenantRejected()
		if refuseErr == nil {
			refuseErr = refusal
		}
		if rejectMsg == "" {
			rejectMsg, rejectTenant = status.Convert(refusal).Message(), who
		}
	}
	for i := 0; i < rls.Len(); i++ {
		res := rls.At(i).Resource()
		producer, _ := strAttr(res.Attributes(), resAttrProducer)
		hostID, _ := strAttr(res.Attributes(), wire.IdentityHostID)
		tenantID := baseTenant
		if rt, ok := strAttr(res.Attributes(), tenant.ResourceAttr); ok && !tenantLocked {
			san, ok := tenant.Sanitize(rt)
			if !ok {
				refuse(i, status.Errorf(codes.InvalidArgument, "invalid %s resource attribute %q", tenant.ResourceAttr, rt), rt)
				continue
			}
			tenantID = san
		}
		if s.authorize != nil && !s.authorize(ctx, tenantID) {
			// The token authenticated (the interceptor passed) but is not
			// bound to this tenant: permanent, do not retry (#104).
			refuse(i, status.Errorf(codes.PermissionDenied, "token not authorized for tenant %q", tenantID), tenantID)
			continue
		}
		engine, err := s.engineFor(tenantID)
		if err != nil {
			// A policy refusal (auto-create off, allowlist, tenant cap) is
			// permanent: InvalidArgument, do not retry. Anything else is a
			// transient store/resolution failure: Unavailable, retry (#111).
			if errors.Is(err, tenant.ErrNotAllowed) {
				refuse(i, status.Errorf(codes.InvalidArgument, "resolving tenant %q: %v", tenantID, err), tenantID)
				continue
			}
			return plogotlp.NewExportResponse(), status.Errorf(codes.Unavailable, "resolving tenant %q: %v", tenantID, err)
		}
		reconciler := s.reconcilerFor(tenantID)
		s.metrics.ensure(tenantID)
		if conflicting, warn := s.conflictsFor(tenantID).observe(producer, hostID); conflicting {
			s.metrics.addProducerConflict(tenantID, conflictReasonSharedInstanceID)
			if warn {
				s.logger.Warn("several machines report under one producer identity", "tenant", tenantID, "producer", producer, "hosts", s.conflictsFor(tenantID).ConflictingHosts(producer), "window", conflictWindow)
			}
		}
		s.observeHostClaims(tenantID, producer, hostID, res.Attributes())
		atHandled, atSkipped, atRejected, atDropped := handled, skipped, rejected, len(dropped)
		sls := rls.At(i).ScopeLogs()
		var routeErr error
		batchErr := engine.Batch(func(b *change.Batch) {
			for j := 0; j < sls.Len() && routeErr == nil; j++ {
				// One scope per collection method, and it covers the records
				// inside it: naming it here is what lets a change say which
				// collector observed it (#394).
				scope := sls.At(j).Scope().Name()
				b.SetScope(scope)
				recs := sls.At(j).LogRecords()
				for k := 0; k < recs.Len(); k++ {
					lr := recs.At(k)
					ok, drop, err := routeRecordVocab(b, lr, producer, !s.acceptUnknown)
					if ok && s.acceptUnknown && err == nil {
						if typ, tok := strAttr(lr.Attributes(), attrEntityType); tok && !model.IsKnownEntityType(model.StoredType(typ)) {
							s.metrics.unknownTypeAccepted(tenantID)
						}
					}
					dropped = append(dropped, drop...)
					if err != nil {
						// A contract violation is permanent and per-record:
						// reject this record (reported via partial success,
						// below) and keep its valid siblings — a retry could
						// never make it valid, and failing the export would
						// poison the whole producer stream (#109). Its embedded
						// relationships are skipped with it.
						if errors.Is(err, errInvalidRecord) {
							rejected++
							if rejectMsg == "" {
								rejectMsg, rejectTenant = err.Error(), tenantID
							}
							continue
						}
						routeErr = err
						break
					}
					// Embedded relationships ride on entity-state events (spec PR
					// #4836); reconcile them additively alongside routeRecord.
					edrop, ebeliefs, eerr := reconciler.handleVocabHost(b, lr, producer, hostID, scope, !s.acceptUnknown)
					dropped = append(dropped, edrop...)
					for _, bn := range ebeliefs {
						s.metrics.addInertBelief(tenantID, bn.relType, bn.reason)
						if inertMsg == "" {
							inertMsg, inertProducer, inertTenant = bn.reason+" on "+bn.relType, producer, tenantID
						}
						inert++
					}
					if eerr != nil {
						// Same per-record split as above: an unregistered
						// relationship.type can never become valid, so the record
						// is rejected via partial success — its valid descriptors
						// and sibling records were already applied and stay.
						if errors.Is(eerr, errInvalidRecord) {
							rejected++
							if rejectMsg == "" {
								rejectMsg, rejectTenant = eerr.Error(), tenantID
							}
							continue
						}
						routeErr = eerr
						break
					}
					if ok {
						handled++
					} else {
						skipped++
					}
				}
			}
		})
		// Routing and flush failures are retriable: the batch is a staged unit
		// of work, so a failed flush leaves no trace in the projection and
		// nothing was broadcast — the producer's retry re-classifies every
		// observation against durable state and regenerates the lost events.
		if routeErr != nil {
			// Contract violations were already split off as per-record partial
			// success; what reaches here is engine-internal, hence retriable.
			return plogotlp.NewExportResponse(), status.Errorf(codes.Unavailable, "routing log record: %v", routeErr)
		}
		if batchErr != nil {
			return plogotlp.NewExportResponse(), status.Errorf(codes.Unavailable, "ingest batch: %v", batchErr)
		}
		c := perTenant[tenantID]
		if c == nil {
			c = &tenantCounts{}
			perTenant[tenantID] = c
		}
		c.handled += handled - atHandled
		c.skipped += skipped - atSkipped
		c.rejected += rejected - atRejected
		c.dropped += len(dropped) - atDropped
	}
	if len(dropped) > 0 {
		// Non-scalar attribute values are dropped (producers must send flat scalar
		// maps) — surface it, never lose data silently.
		s.logger.Warn("dropped non-scalar attribute values at ingest boundary", "keys", dropped)
	}
	if skipped > 0 {
		s.logger.Debug("otlp export processed", "entity_events", handled, "ignored", skipped)
	}
	for t, c := range perTenant {
		s.metrics.addRecords(t, "handled", c.handled)
		s.metrics.addRecords(t, "ignored", c.skipped)
		s.metrics.addRecords(t, "rejected", c.rejected)
		s.metrics.addDroppedValues(t, c.dropped)
	}
	if refusedRLs > 0 && refusedRLs == rls.Len() {
		// Every producer was refused for tenant-policy reasons. Return the
		// first refusal unchanged, preserving today's single-producer status.
		return plogotlp.NewExportResponse(), refuseErr
	}
	resp = plogotlp.NewExportResponse()
	if rejected > 0 {
		// OTLP partial success: the export as a whole is accepted (no retry),
		// the rejected records — both per-record contract violations and
		// whole-producer tenant refusals — are reported back to the producer.
		ps := resp.PartialSuccess()
		ps.SetRejectedLogRecords(int64(rejected))
		ps.SetErrorMessage(rejectMsg)
		// The tenant is on the line because the counter alone cannot say whose
		// records were refused when several tenants share a server (#405).
		s.logger.Warn("rejected entity records violating the wire contract",
			"rejected", rejected, "tenant", rejectTenant, "first_error", rejectMsg)
	}
	if inert > 0 {
		// NOT a rejection and NOT reported in partial_success: the edges are
		// stored exactly as sent (ADR 0022). What is wrong is that the producer
		// stated a belief that changes no answer and had no way to find out
		// (#544). The producer is named here rather than on the counter, where it
		// would be a caller-supplied label of unbounded cardinality.
		s.logger.Warn("belief attributes accepted that no decision will use: the edges are stored and change no answer",
			"inert", inert, "tenant", inertTenant, "producer", inertProducer, "first_case", inertMsg)
	}
	return resp, nil
}

// resAttrHostName is the OpenTelemetry resource attribute naming the machine.
const resAttrHostName = "host.name"

// observeHostClaims flags a host identity claimed twice: one host.id under
// several agents, or one host name under several host.id values. Toise only
// reports it; which machine holds the identity is decided at the source.
func (s *logsServer) observeHostClaims(tenantID, producer, hostID string, attrs pcommon.Map) {
	if conflicting, warn := s.detectorFor(s.hostClaims, tenantID).observe(hostID, producer); conflicting {
		s.metrics.addIdentityConflict(tenantID, conflictReasonSharedHostID)
		if warn {
			s.logger.Warn("several agents report one host.id", "tenant", tenantID, "host_id", hostID, "producers", s.detectorFor(s.hostClaims, tenantID).ConflictingHosts(hostID), "window", conflictWindow)
		}
	}
	name, _ := strAttr(attrs, resAttrHostName)
	key := hostNameKey(name)
	shared, warn := s.detectorFor(s.nameClaims, tenantID).observe(key, hostID)
	if shared {
		s.metrics.addIdentityConflict(tenantID, conflictReasonSharedHostName)
		if warn {
			s.logger.Warn("one host name reports under several host.id", "tenant", tenantID, "host_name", name, "host_ids", s.detectorFor(s.nameClaims, tenantID).ConflictingHosts(key), "window", conflictWindow)
		}
	}
	// A name that took a new host.id while the old one is silent: the machine
	// was identified anew, and its history before lives under the old host.
	_, warn = s.historyFor(tenantID).observe(key, hostID)
	if current, former, ok := s.historyFor(tenantID).Replacement(key, conflictWindow); ok && current == hostID {
		s.metrics.addIdentityConflict(tenantID, conflictReasonReplacedHostID)
		if warn {
			s.logger.Warn("a host name reports under a new host.id", "tenant", tenantID, "host_name", name, "host_id", current, "former_host_ids", former, "window", replacementWindow)
		}
	}
}
