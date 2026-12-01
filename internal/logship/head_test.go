package logship

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// captureLogger collects log record messages for inspection in tests.
type captureLogger struct {
	mu       sync.Mutex
	messages []string
}

func (c *captureLogger) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, r.Message)
	return nil
}

func (c *captureLogger) Enabled(context.Context, slog.Level) bool { return true }

func (c *captureLogger) WithAttrs(attrs []slog.Attr) slog.Handler {
	return c
}

func (c *captureLogger) WithGroup(name string) slog.Handler { return c }

func (c *captureLogger) logger() *slog.Logger {
	return slog.New(c)
}

func (c *captureLogger) has(msg string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.messages {
		if m == msg {
			return true
		}
	}
	return false
}

// TestShipWritesHeadMarker verifies Ship updates the head marker after each put.
func TestShipWritesHeadMarker(t *testing.T) {
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	sh := New(sink)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c"), ev("d"), ev("e")}}
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	h, ok, err := sh.ReadHead(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected head marker to exist")
	}
	if h.Seq != 5 {
		t.Fatalf("head Seq = %d, want 5", h.Seq)
	}
	src.events = append(src.events, ev("f"), ev("g"))
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	h, ok, err = sh.ReadHead(context.Background(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected head marker to exist after second ship")
	}
	if h.Seq != 7 {
		t.Fatalf("head Seq = %d, want 7", h.Seq)
	}
}

// TestReplayFailsWhenTheLastSegmentIsLost verifies replay detects a truncated chain.
func TestReplayFailsWhenTheLastSegmentIsLost(t *testing.T) {
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	sh := New(sink)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	src.events = append(src.events, ev("d"), ev("e"))
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	if ierr := sink.Delete(context.Background(), segmentName("acme", 3, 5)); ierr != nil {
		t.Fatal(ierr)
	}
	calls := 0
	_, err = sh.ReplayChecked(context.Background(), "acme", func(model.Event) error {
		calls++
		return nil
	})
	if err == nil {
		t.Fatal("expected error from ReplayChecked")
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error %q does not contain %q", err.Error(), "missing")
	}
	if calls != 0 {
		t.Fatalf("apply called %d times, want 0", calls)
	}
}

// TestReplayWithoutHeadMarkerSaysSo verifies replay succeeds without a head marker.
func TestReplayWithoutHeadMarkerSaysSo(t *testing.T) {
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	sh := New(sink)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	if ierr := sink.Delete(context.Background(), headName("acme")); ierr != nil {
		t.Fatal(ierr)
	}
	calls := 0
	report, err := sh.ReplayChecked(context.Background(), "acme", func(model.Event) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if report.HeadChecked {
		t.Fatal("expected HeadChecked to be false")
	}
	if calls != 3 {
		t.Fatalf("apply called %d times, want 3", calls)
	}
}

// TestReplayHeadBehindTheChainIsNotAnError verifies a stale head is tolerated.
func TestReplayHeadBehindTheChainIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	sh := New(sink)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	stale, err := sink.Get(context.Background(), headName("acme"))
	if err != nil {
		t.Fatal(err)
	}
	src.events = append(src.events, ev("d"), ev("e"))
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	if ierr := sink.Put(context.Background(), headName("acme"), stale); ierr != nil {
		t.Fatal(ierr)
	}
	calls := 0
	report, err := sh.ReplayChecked(context.Background(), "acme", func(model.Event) error {
		calls++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.HeadChecked {
		t.Fatal("expected HeadChecked to be true")
	}
	if calls != 5 {
		t.Fatalf("apply called %d times, want 5", calls)
	}
}

// TestReplayAfterBaseDetectsLostTail verifies replay checks the chain after a base.
func TestReplayAfterBaseDetectsLostTail(t *testing.T) {
	tl := newTimeline(t, nil)
	tl.retention = 24 * time.Hour
	tl.interval = 12 * time.Hour
	for _, off := range []time.Duration{0, 13 * time.Hour, 26 * time.Hour} {
		if ierr := tl.step(off); ierr != nil {
			t.Fatal(ierr)
		}
	}
	if ierr := tl.step(27 * time.Hour); ierr != nil {
		t.Fatal(ierr)
	}
	if ierr := tl.sh.sink.Delete(context.Background(), segmentName("acme", 6, 8)); ierr != nil {
		t.Fatal(ierr)
	}
	_, err := tl.sh.ReplayChecked(context.Background(), "acme", func(model.Event) error {
		return nil
	})
	if err == nil {
		t.Fatal("expected error from ReplayChecked")
	}
	if !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error %q does not contain %q", err.Error(), "missing")
	}
}

// TestCompactLogsBaseAndDeletion verifies Compact emits log records for base writes and deletions.
func TestCompactLogsBaseAndDeletion(t *testing.T) {
	cl := &captureLogger{}
	tl := newTimeline(t, nil)
	tl.retention = 24 * time.Hour
	tl.interval = 12 * time.Hour
	tl.sh.SetLogger(cl.logger())
	for _, off := range []time.Duration{0, 13 * time.Hour, 26 * time.Hour, 39 * time.Hour, 52 * time.Hour} {
		if ierr := tl.step(off); ierr != nil {
			t.Fatal(ierr)
		}
	}
	if !cl.has("log shipping base written") {
		t.Fatal("expected a \"log shipping base written\" log record")
	}
	if !cl.has("log shipping segments deleted") {
		t.Fatal("expected a \"log shipping segments deleted\" log record")
	}
}

// TestShipBringsALaggingHeadUpToDate pins that a head marker left behind by a
// failed write is rewritten on the next pass, even with nothing new to ship.
func TestShipBringsALaggingHeadUpToDate(t *testing.T) {
	ctx := context.Background()
	sink, err := NewFileSink(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, serr := New(sink).Ship(ctx, "acme", src); serr != nil {
		t.Fatal(serr)
	}
	stale, gerr := sink.Get(ctx, headName("acme"))
	if gerr != nil {
		t.Fatal(gerr)
	}
	src.events = append(src.events, ev("d"), ev("e"))
	if _, serr := New(sink).Ship(ctx, "acme", src); serr != nil {
		t.Fatal(serr)
	}
	if perr := sink.Put(ctx, headName("acme"), stale); perr != nil {
		t.Fatal(perr)
	}
	// A fresh process, nothing new to ship.
	if n, serr := New(sink).Ship(ctx, "acme", src); serr != nil || n != 0 {
		t.Fatalf("Ship = (%d, %v), want (0, nil)", n, serr)
	}
	h, ok, rerr := New(sink).ReadHead(ctx, "acme")
	if rerr != nil || !ok || h.Seq != 5 {
		t.Fatalf("ReadHead = (%+v, %v, %v), want Seq 5", h, ok, rerr)
	}
}
