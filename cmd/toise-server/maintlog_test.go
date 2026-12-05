package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func newTestLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestLogMaintFailureCanceled(t *testing.T) {
	logger, buf := newTestLogger()
	stopped, stop := context.WithCancel(context.Background())
	stop()
	logMaintFailure(stopped, logger, "log shipping failed", fmt.Errorf("put x: %w", context.Canceled), "tenant", "3")
	out := buf.String()
	if !strings.Contains(out, "level=INFO") {
		t.Errorf("expected level=INFO, got %q", out)
	}
	if !strings.Contains(out, "(interrupted by shutdown)") {
		t.Errorf("expected shutdown suffix, got %q", out)
	}
	if !strings.Contains(out, "tenant=3") {
		t.Errorf("expected tenant attr, got %q", out)
	}
}

func TestLogMaintFailureError(t *testing.T) {
	logger, buf := newTestLogger()
	logMaintFailure(context.Background(), logger, "annotation sync failed", errors.New("disk full"), "tenant", "3")
	out := buf.String()
	if !strings.Contains(out, "level=ERROR") {
		t.Errorf("expected level=ERROR, got %q", out)
	}
	if !strings.Contains(out, "annotation sync failed") {
		t.Errorf("expected plain message, got %q", out)
	}
	if strings.Contains(out, "(interrupted by shutdown)") {
		t.Errorf("unexpected shutdown suffix, got %q", out)
	}
	if !strings.Contains(out, "tenant=3") {
		t.Errorf("expected tenant attr, got %q", out)
	}
}

func TestLogMaintFailureCanceledWhileRunning(t *testing.T) {
	logger, buf := newTestLogger()
	logMaintFailure(context.Background(), logger, "log shipping failed", fmt.Errorf("put x: %w", context.Canceled), "tenant", "3")
	out := buf.String()
	if !strings.Contains(out, "level=ERROR") || strings.Contains(out, "(interrupted by shutdown)") {
		t.Errorf("a cancellation while the server runs must stay an error, got %q", out)
	}
}
