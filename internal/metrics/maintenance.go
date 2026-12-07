package metrics

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Maintenance instruments the per-tenant background loops (liveness sweep,
// heartbeat coalescing, retention pruning, snapshots): how often each op runs,
// whether it fails, and how long the last pass took. These carry a tenant
// label — the aggregate gauges sum across tenants, which is exactly what hides
// a single tenant's failing or slowing maintenance (#143). Cardinality is
// bounded by the open-tenant cap.
type Maintenance struct {
	runs     *prometheus.CounterVec // op, outcome, tenant
	duration *prometheus.GaugeVec   // op, tenant
}

// NewMaintenance builds the maintenance instruments.
func NewMaintenance() *Maintenance {
	return &Maintenance{
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "toise_maintenance_runs_total",
			Help: "Background maintenance passes, by op (sweep, coalesce, prune, snapshot), outcome (ok, error, canceled), and tenant. canceled counts only passes cut by the server's own shutdown, so it moves after the last scrape and is not seen in operation.",
		}, []string{"op", "outcome", "tenant"}),
		duration: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "toise_maintenance_last_duration_seconds",
			Help: "Duration of the most recent maintenance pass, by op and tenant.",
		}, []string{"op", "tenant"}),
	}
}

// Collectors returns the underlying collectors for registration.
func (m *Maintenance) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.runs, m.duration}
}

// Observe runs fn as one maintenance pass and records its outcome and
// duration. A nil *Maintenance observes nothing and just runs fn. ctx is the
// server's lifetime: a cancellation counts as "canceled" only once ctx itself
// is done, so a failure that merely wraps context.Canceled stays an error.
func (m *Maintenance) Observe(ctx context.Context, op, tenant string, fn func() error) error {
	if m == nil {
		return fn()
	}
	start := time.Now()
	err := fn()
	m.duration.WithLabelValues(op, tenant).Set(time.Since(start).Seconds())
	outcome := "ok"
	if err != nil {
		if CutByShutdown(ctx, err) {
			outcome = "canceled"
		} else {
			outcome = "error"
		}
	}
	m.runs.WithLabelValues(op, outcome, tenant).Inc()
	return err
}

// CutByShutdown reports whether err is the cancellation of ctx itself: a pass
// interrupted because the server is stopping, not a failure.
func CutByShutdown(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, context.Canceled)
}
