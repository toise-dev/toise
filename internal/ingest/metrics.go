package ingest

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/toise-dev/toise/internal/model"
)

// durationBuckets bracket the usual client deadlines (5 s, 10 s, 30 s, 60 s):
// during an incident the question is whether the server answered before the
// client gave up, so an observation must land in a bucket that names the
// deadline it crossed rather than between two anonymous ones.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// Metrics are the hot-path ingest counters: unlike the scrape-time state
// collector (internal/metrics, #44), these count events that cannot be
// reconstructed from live state — export outcomes, per-record results, tenant
// rejections, dropped attribute values. Without them a stalled or erroring
// producer is invisible until the liveness sweep starts deleting its entities
// (#113). A nil *Metrics is valid and counts nothing.
//
// The per-record counters carry the tenant, because on a multi-tenant server a
// bare total answers the wrong question: it says that something, somewhere, was
// refused, and the operator's question is whether THEIR tenant's data is
// getting in (#405). A total at zero still proves the absence for every tenant;
// it is a non-zero total that cannot be attributed.
type Metrics struct {
	// exports counts requests, not records, and a request is not per-tenant: one
	// OTLP stream can carry several tenants via the tenant.id resource attribute,
	// and a request rejected before tenant resolution has none at all. Labeling
	// it would invent an attribution the data does not support.
	exports *prometheus.CounterVec // outcome: ok|error
	records *prometheus.CounterVec // tenant, result: handled|ignored|rejected
	// droppedValues and unknownTypes are per-record, so they carry the tenant.
	droppedValues *prometheus.CounterVec // tenant
	unknownTypes  *prometheus.CounterVec // tenant
	// inertBeliefs counts belief attributes that no decision will use. It carries
	// the RELATION TYPE because the two cases it covers are different statements:
	// on same_as the confidence is unreadable, so the edge is stored and the
	// canonical overlay ignores it; on resolves_to the confidence is perfectly
	// readable and nothing reads it, because every reader gates on same_as. The
	// producer cannot tell the two apart from outside, which is the whole point.
	//
	// It does NOT carry the producer. A producer identity is caller-supplied, and
	// labeling it would let an unauthenticated caller mint unbounded series — the
	// same reason tenantRejections stays unlabeled. The producer is named on the
	// warning line instead, where cardinality costs nothing.
	inertBeliefs *prometheus.CounterVec // tenant, relation_type, reason
	// producerConflicts counts exports from a producer identity under which
	// several distinct host.id values report within the conflict window. It
	// carries the tenant and a closed-set reason but NOT the producer, which is
	// caller-supplied and therefore of unbounded cardinality; the producer is
	// named on the warning line instead.
	producerConflicts *prometheus.CounterVec // tenant, reason
	// identityConflicts counts exports whose host.id several agents report.
	// Same labeling rule as producerConflicts.
	identityConflicts *prometheus.CounterVec // tenant, reason
	// tenantRejections stays unlabeled ON PURPOSE. It counts ids that FAILED
	// validation, and on an open server that value is caller-supplied: labeling
	// it would hand an unauthenticated caller a way to mint unbounded series.
	tenantRejections prometheus.Counter
	// exportDuration carries no tenant, for the same reason exports does not:
	// one request can span several tenants. It is observed for EVERY outcome —
	// success, error or refusal — because the client's deadline does not care
	// how the export ended; during a DeadlineExceeded incident this is the one
	// series that says whether the server was the slow side.
	exportDuration prometheus.Histogram
	// batchDuration carries the tenant, unlike exportDuration, because one
	// engine.Batch call serves exactly one ResourceLogs — one producer of one
	// tenant — so the duration IS attributable, and on a shared server the
	// operator's question is whose batches are slow (#405).
	batchDuration *prometheus.HistogramVec // tenant
}

// NewMetrics builds the ingest counters, pre-registering every label value so
// the series exist (at zero) from the first scrape. Tenant-labeled series
// cannot be pre-registered here — the tenants are not known yet — so ensure
// registers them the first time a tenant is seen at ingest, which keeps the
// same property from that moment on: a tenant that has ever been seen has all
// its result series, and a zero is then a measured zero rather than a gap.
func NewMetrics() *Metrics {
	m := &Metrics{
		exports: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_exports_total",
			Help: "OTLP export requests, by outcome (ok, error).",
		}, []string{"outcome"}),
		records: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_records_total",
			Help: "Log records seen at ingest, by result (handled entity events, ignored non-entity records, rejected contract violations).",
		}, []string{"tenant", "result"}),
		droppedValues: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_attr_values_dropped_total",
			Help: "Non-scalar attribute values dropped at the ingest boundary, by tenant.",
		}, []string{"tenant"}),
		tenantRejections: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "toise_ingest_tenant_rejections_total",
			Help: "Exports rejected for an invalid tenant id (X-Scope-OrgID metadata or tenant.id resource attribute). Deliberately unlabeled: the rejected id is caller-supplied.",
		}),
		unknownTypes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_unknown_type_records_total",
			Help: "Records accepted with an entity type outside the built-in registry (accept_unknown_types), by tenant.",
		}, []string{"tenant"}),
		inertBeliefs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_inert_beliefs_total",
			Help: "Belief attributes stored at ingest that no decision will use, by tenant, relation type and reason. " +
				"A same_as whose confidence is absent, non-numeric or out of [0,1] is stored and collapses nothing; " +
				"a resolves_to confidence is readable and read by nothing. Both leave a producer believing it published " +
				"something that changes no answer.",
		}, []string{"tenant", "relation_type", "reason"}),
		producerConflicts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_producer_conflicts_total",
			Help: "Exports from a producer identity shared by several machines (distinct host.id within the conflict window), by tenant and reason.",
		}, []string{"tenant", "reason"}),
		identityConflicts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_ingest_identity_conflicts_total",
			Help: "Exports whose host.id several agents report within the conflict window (shared_host_id: machines cloned with one identity), by tenant and reason.",
		}, []string{"tenant", "reason"}),
		exportDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "toise_ingest_export_duration_seconds",
			Help:    "Total duration of OTLP export requests, observed whatever the outcome (success, error, refusal).",
			Buckets: durationBuckets,
		}),
		batchDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "toise_ingest_batch_duration_seconds",
			Help:    "Duration of one ingest batch (one ResourceLogs, i.e. one producer), by tenant, observed whether the batch succeeds or fails.",
			Buckets: durationBuckets,
		}, []string{"tenant"}),
	}
	for _, v := range []string{"ok", "error"} {
		m.exports.WithLabelValues(v)
	}
	return m
}

// recordResults are the values of the records counter's result label, listed so
// ensure can pre-register all of them for a tenant at once.
var recordResults = [...]string{"handled", "ignored", "rejected"}

// inertBeliefCases are the (relation type, reason) pairs the ingest boundary can
// report, listed so ensure pre-registers them per tenant: a zero here must be a
// measured zero, exactly as for the record results. The vocabulary is closed and
// matches the conformance kit's own messages word for word, so the producer-side
// check and the server-side counter cannot describe the same defect differently.
var inertBeliefCases = [...][2]string{
	{model.RelSameAs, "no_confidence"},
	{model.RelSameAs, "confidence_not_numeric"},
	{model.RelSameAs, "confidence_out_of_range"},
	{model.RelResolvesTo, "relation_has_no_reader"},
}

// ensure creates a tenant's series at zero, so that a tenant which has been
// seen but has had nothing rejected reads as a measured zero instead of an
// absent series. A missing series and a zero one mean very different things to
// whoever reads the answer, and only one of them is a success.
func (m *Metrics) ensure(tenant string) {
	if m == nil || tenant == "" {
		return
	}
	for _, r := range recordResults {
		m.records.WithLabelValues(tenant, r)
	}
	m.droppedValues.WithLabelValues(tenant)
	m.unknownTypes.WithLabelValues(tenant)
	for _, c := range inertBeliefCases {
		m.inertBeliefs.WithLabelValues(tenant, c[0], c[1])
	}
	m.producerConflicts.WithLabelValues(tenant, conflictReasonSharedInstanceID)
	m.identityConflicts.WithLabelValues(tenant, conflictReasonSharedHostID)
	// Same property for the batch duration: a tenant seen once but never
	// timed must read as zero samples, not as an absent series.
	m.batchDuration.WithLabelValues(tenant)
}

// Collectors returns the underlying collectors for registration on a
// Prometheus registry (alongside the scrape-time state collector).
func (m *Metrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.exports, m.records, m.droppedValues, m.tenantRejections, m.unknownTypes, m.inertBeliefs, m.producerConflicts, m.identityConflicts, m.exportDuration, m.batchDuration}
}

func (m *Metrics) export(ok bool) {
	if m == nil {
		return
	}
	outcome := "ok"
	if !ok {
		outcome = "error"
	}
	m.exports.WithLabelValues(outcome).Inc()
}

func (m *Metrics) observeExport(d time.Duration) {
	if m == nil {
		return
	}
	m.exportDuration.Observe(d.Seconds())
}

func (m *Metrics) observeBatch(tenant string, d time.Duration) {
	if m == nil || tenant == "" {
		return
	}
	m.batchDuration.WithLabelValues(tenant).Observe(d.Seconds())
}

func (m *Metrics) addRecords(tenant, result string, n int) {
	if m == nil || n == 0 {
		return
	}
	m.records.WithLabelValues(tenant, result).Add(float64(n))
}

func (m *Metrics) addInertBelief(tenant, relationType, reason string) {
	if m == nil || tenant == "" {
		return
	}
	m.inertBeliefs.WithLabelValues(tenant, relationType, reason).Inc()
}

func (m *Metrics) addProducerConflict(tenant, reason string) {
	if m == nil || tenant == "" {
		return
	}
	m.producerConflicts.WithLabelValues(tenant, reason).Inc()
}

func (m *Metrics) addIdentityConflict(tenant, reason string) {
	if m == nil || tenant == "" {
		return
	}
	m.identityConflicts.WithLabelValues(tenant, reason).Inc()
}

func (m *Metrics) addDroppedValues(tenant string, n int) {
	if m == nil || n == 0 {
		return
	}
	m.droppedValues.WithLabelValues(tenant).Add(float64(n))
}

func (m *Metrics) unknownTypeAccepted(tenant string) {
	if m == nil {
		return
	}
	m.unknownTypes.WithLabelValues(tenant).Inc()
}

func (m *Metrics) tenantRejected() {
	if m == nil {
		return
	}
	m.tenantRejections.Inc()
}
