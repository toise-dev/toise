package metrics

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestObserveOutcomes(t *testing.T) {
	m := NewMaintenance()
	live := context.Background()
	stopped, stop := context.WithCancel(context.Background())
	stop()

	if err := m.Observe(live, "logship", "1", func() error { return nil }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	boom := errors.New("disk full")
	if err := m.Observe(live, "logship", "1", func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("expected boom, got %v", err)
	}
	wrapped := fmt.Errorf("put x: %w", context.Canceled)
	if err := m.Observe(stopped, "logship", "1", func() error { return wrapped }); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	// The same cancellation while the server is still running is a real failure.
	if err := m.Observe(live, "logship", "1", func() error { return wrapped }); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	if got := testutil.ToFloat64(m.runs.WithLabelValues("logship", "ok", "1")); got != 1 {
		t.Errorf("ok = %v, want 1", got)
	}
	if got := testutil.ToFloat64(m.runs.WithLabelValues("logship", "error", "1")); got != 2 {
		t.Errorf("error = %v, want 2", got)
	}
	if got := testutil.ToFloat64(m.runs.WithLabelValues("logship", "canceled", "1")); got != 1 {
		t.Errorf("canceled = %v, want 1", got)
	}
}

func TestObserveNilReceiver(t *testing.T) {
	var m *Maintenance
	if err := m.Observe(context.Background(), "logship", "1", func() error { return nil }); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	boom := errors.New("boom")
	if err := m.Observe(context.Background(), "logship", "1", func() error { return boom }); !errors.Is(err, boom) {
		t.Errorf("expected boom, got %v", err)
	}
}
