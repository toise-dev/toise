package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// LogShipping records the outcome of shipping log segments to the shipping target (a directory or an S3 bucket).
//
// It exists because a pass that ships nothing looks, to every instrument that
// was there before, exactly like a healthy one: shipping failures were already
// counted by toise_maintenance_runs_total{op="logship",outcome="error"}, but a
// shipper that quietly stops shipping succeeds on every pass, and the only
// trace of a real shipment was an INFO line "log segment shipped". An operator
// could not tell a silent shipper from a busy one without reading logs.
//
// The last-shipped timestamp fixes that: alerting on `time() minus
// toise_logship_last_shipped_timestamp_seconds` above a few ship intervals
// catches a stalled shipper without a log search. It only moves when a segment
// actually leaves, so it is absent for a tenant that never shipped anything,
// and absent on a replica that does not ship at all — absence carries the
// meaning, which a zero-initialized series could not.
//
// Cardinality is the tenants only, bounded by the open-tenant cap.
type LogShipping struct {
	segments *prometheus.CounterVec // tenant
	events   *prometheus.CounterVec // tenant
	lastAt   *prometheus.GaugeVec   // tenant
}

// NewLogShipping builds the log-shipping instruments.
func NewLogShipping() *LogShipping {
	return &LogShipping{
		segments: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_logship_segments_total",
			Help: "Log segments this replica has written to the shipping target, by tenant. A pass ships everything new as one segment, so this rises by one per pass that found new events.",
		}, []string{"tenant"}),
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_logship_events_total",
			Help: "Events carried by the log segments this replica has shipped, by tenant.",
		}, []string{"tenant"}),
		lastAt: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "toise_logship_last_shipped_timestamp_seconds",
			Help: "When this replica last wrote a log segment to the shipping target, by tenant, as seconds since the epoch on this replica's clock. Set only when a segment is actually written; a missing series means the tenant has never shipped from here. Alert on time() minus it.",
		}, []string{"tenant"}),
	}
}

// Collectors returns the underlying collectors for registration.
func (l *LogShipping) Collectors() []prometheus.Collector {
	return []prometheus.Collector{l.segments, l.events, l.lastAt}
}

// Shipped records one segment that actually left this replica, carrying
// events events, written at at. A pass with no events ships nothing and
// records nothing — an empty pass is the silent case this type exists to
// expose, not to hide. A nil *LogShipping records nothing, so a caller
// without metrics needs no guard.
func (l *LogShipping) Shipped(tenantID string, events int, at time.Time) {
	if l == nil {
		return
	}
	if events <= 0 {
		return
	}
	t := tenantOrUnknown(tenantID)
	l.segments.WithLabelValues(t).Inc()
	l.events.WithLabelValues(t).Add(float64(events))
	l.lastAt.WithLabelValues(t).Set(float64(at.Unix()))
}
