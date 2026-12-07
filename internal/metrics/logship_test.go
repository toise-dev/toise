package metrics

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

func newRegisteredLogShipping(t *testing.T) (*LogShipping, *prometheus.Registry) {
	t.Helper()
	l := NewLogShipping()
	reg := prometheus.NewPedanticRegistry()
	for _, c := range l.Collectors() {
		if err := reg.Register(c); err != nil {
			t.Fatalf("registering collector: %v", err)
		}
	}
	return l, reg
}

func valueForTenant(t *testing.T, reg *prometheus.Registry, metricName, tenant string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gathering metrics: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != metricName {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if lp.GetName() == "tenant" && lp.GetValue() == tenant {
					switch mf.GetType() {
					case dto.MetricType_COUNTER:
						return m.GetCounter().GetValue()
					case dto.MetricType_GAUGE:
						return m.GetGauge().GetValue()
					default:
						t.Fatalf("unexpected type for %s", metricName)
					}
				}
			}
		}
	}
	t.Fatalf("no series %s{tenant=%q}", metricName, tenant)
	return 0
}

func TestLogShippingCountsSegmentsAndEvents(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	l, reg := newRegisteredLogShipping(t)
	l.Shipped("t1", 5, t0)
	l.Shipped("t1", 7, t0.Add(30*time.Second))
	if got := valueForTenant(t, reg, "toise_logship_segments_total", "t1"); got != 2 {
		t.Errorf("segments = %v, want 2", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_events_total", "t1"); got != 12 {
		t.Errorf("events = %v, want 12", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_last_shipped_timestamp_seconds", "t1"); got != float64(t0.Add(30*time.Second).Unix()) {
		t.Errorf("last shipped timestamp = %v, want %v", got, float64(t0.Add(30*time.Second).Unix()))
	}
}

func TestLogShippingSeparatesTenants(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	l, reg := newRegisteredLogShipping(t)
	l.Shipped("t1", 3, t0)
	l.Shipped("t2", 4, t0.Add(time.Second))
	if got := valueForTenant(t, reg, "toise_logship_segments_total", "t1"); got != 1 {
		t.Errorf("t1 segments = %v, want 1", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_events_total", "t1"); got != 3 {
		t.Errorf("t1 events = %v, want 3", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_last_shipped_timestamp_seconds", "t1"); got != float64(t0.Unix()) {
		t.Errorf("t1 timestamp = %v, want %v", got, float64(t0.Unix()))
	}
	if got := valueForTenant(t, reg, "toise_logship_segments_total", "t2"); got != 1 {
		t.Errorf("t2 segments = %v, want 1", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_events_total", "t2"); got != 4 {
		t.Errorf("t2 events = %v, want 4", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_last_shipped_timestamp_seconds", "t2"); got != float64(t0.Add(time.Second).Unix()) {
		t.Errorf("t2 timestamp = %v, want %v", got, float64(t0.Add(time.Second).Unix()))
	}
}

func TestLogShippingIgnoresEmptyPass(t *testing.T) {
	l, reg := newRegisteredLogShipping(t)
	l.Shipped("t1", 0, time.Unix(1700000000, 0))
	l.Shipped("t1", -1, time.Unix(1700000000, 0))
	for _, name := range []string{
		"toise_logship_segments_total",
		"toise_logship_events_total",
		"toise_logship_last_shipped_timestamp_seconds",
	} {
		if n, err := testutil.GatherAndCount(reg, name); err != nil {
			t.Fatalf("GatherAndCount(%s): %v", name, err)
		} else if n != 0 {
			t.Errorf("%s has %d series, want 0", name, n)
		}
	}
}

func TestLogShippingNilIsSafe(t *testing.T) {
	var l *LogShipping
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil Shipped panicked: %v", r)
		}
	}()
	l.Shipped("t1", 3, time.Now())
}

func TestLogShippingEmptyTenantIsUnknown(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	l, reg := newRegisteredLogShipping(t)
	l.Shipped("", 1, t0)
	if got := valueForTenant(t, reg, "toise_logship_segments_total", "unknown"); got != 1 {
		t.Errorf("unknown segments = %v, want 1", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_events_total", "unknown"); got != 1 {
		t.Errorf("unknown events = %v, want 1", got)
	}
	if got := valueForTenant(t, reg, "toise_logship_last_shipped_timestamp_seconds", "unknown"); got != float64(t0.Unix()) {
		t.Errorf("unknown timestamp = %v, want %v", got, float64(t0.Unix()))
	}
}

func TestLogShippingRegistersCleanly(t *testing.T) {
	l := NewLogShipping()
	reg := prometheus.NewPedanticRegistry()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("MustRegister panicked: %v", r)
		}
	}()
	reg.MustRegister(l.Collectors()...)
}
