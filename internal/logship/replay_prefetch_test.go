package logship

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

type slowSink struct {
	Sink
	mu     sync.Mutex
	delay  map[string]time.Duration
	errs   map[string]error
	hook   func(name string)
	gets   atomic.Int64
	cur    atomic.Int64
	maxCur atomic.Int64
}

func newSlowSink(sink Sink) *slowSink {
	return &slowSink{Sink: sink, delay: map[string]time.Duration{}, errs: map[string]error{}}
}

func (s *slowSink) Get(ctx context.Context, name string) ([]byte, error) {
	s.gets.Add(1)
	c := s.cur.Add(1)
	for {
		m := s.maxCur.Load()
		if c <= m || s.maxCur.CompareAndSwap(m, c) {
			break
		}
	}
	defer s.cur.Add(-1)

	s.mu.Lock()
	hook, delay, err := s.hook, s.delay[name], s.errs[name]
	s.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if err != nil {
		return nil, err
	}
	return s.Sink.Get(ctx, name)
}

func (s *slowSink) setHook(f func(name string)) {
	s.mu.Lock()
	s.hook = f
	s.mu.Unlock()
}

// buildFixture writes 20 segments [e00..e39] for tenant "acme" and returns the sink.
func buildFixture(t *testing.T) Sink {
	t.Helper()
	dir := t.TempDir()
	sink, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	for k := 0; k < 20; k++ {
		from, to := uint64(2*k), uint64(2*k+2)
		ids := []string{fmt.Sprintf("e%02d", 2*k), fmt.Sprintf("e%02d", 2*k+1)}
		writeTestSegment(t, sink, "acme", from, to, ids)
	}
	return sink
}

func wantAll() []string {
	var w []string
	for i := 0; i < 40; i++ {
		w = append(w, fmt.Sprintf("e%02d", i))
	}
	return w
}

func segK(k int) string { return segmentName("acme", uint64(2*k), uint64(2*k+2)) }

func runReplay(t *testing.T, sink Sink) []string {
	t.Helper()
	var ids []string
	sh := New(sink)
	if err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	}); err != nil {
		t.Fatalf("Replay: %v", err)
	}
	return ids
}

func waitZero(t *testing.T, ss *slowSink) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if ss.cur.Load() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("concurrent Gets did not reach 0; current=%d", ss.cur.Load())
}

func TestReplayPrefetchKeepsOrder(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = time.Duration(20-k) * 3 * time.Millisecond
	}
	got := runReplay(t, ss)
	if !idsEqual(got, wantAll()...) {
		t.Fatalf("applied order = %v", got)
	}
}

func TestReplayPrefetchFetchesConcurrently(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = 20 * time.Millisecond
	}
	got := runReplay(t, ss)
	if !idsEqual(got, wantAll()...) {
		t.Fatalf("applied order = %v", got)
	}
	if m := ss.maxCur.Load(); m <= 1 || m > DefaultReplayFetches {
		t.Fatalf("max concurrent Gets = %d, want in (1,%d]", m, DefaultReplayFetches)
	}
}

func TestReplayPrefetchBoundedWindow(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = 10 * time.Millisecond
	}
	var ids []string
	sh := New(ss)
	sh.SetReplayFetches(3)
	if err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !idsEqual(ids, wantAll()...) {
		t.Fatalf("applied order = %v", ids)
	}
	if m := ss.maxCur.Load(); m > 3 {
		t.Fatalf("max concurrent Gets = %d, want <= 3", m)
	}
}

func TestReplayMissingSegmentInMiddleAppliesNothing(t *testing.T) {
	sink := buildFixture(t)
	if err := sink.Delete(context.Background(), segK(10)); err != nil {
		t.Fatal(err)
	}
	ss := newSlowSink(sink)
	var ids []string
	sh := New(ss)
	err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	})
	if err == nil {
		t.Fatal("want error for missing segment")
	}
	if !strings.Contains(err.Error(), "gap") {
		t.Fatalf("err = %v, want containing \"gap\"", err)
	}
	if len(ids) != 0 {
		t.Fatalf("applied %d events, want 0", len(ids))
	}
	if n := ss.gets.Load(); n != 0 {
		t.Fatalf("Get calls = %d, want 0", n)
	}
}

func TestReplayCorruptSegmentInMiddle(t *testing.T) {
	sink := buildFixture(t)
	corrupt := segK(10)
	mustPut(t, sink, corrupt, []byte("not a segment"))
	ss := newSlowSink(sink)
	var ids []string
	sh := New(ss)
	err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), corrupt) {
		t.Fatalf("err = %v, want containing %q", err, corrupt)
	}
	if !idsEqual(ids, "e00", "e01", "e02", "e03", "e04", "e05", "e06", "e07", "e08", "e09", "e10", "e11", "e12", "e13", "e14", "e15", "e16", "e17", "e18", "e19") {
		t.Fatalf("applied = %v", ids)
	}
}

func TestReplayFetchErrorStopsAndCleansUp(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = 30 * time.Millisecond
	}
	boom := errors.New("boom")
	ss.delay[segK(5)] = 5 * time.Millisecond
	ss.errs[segK(5)] = boom
	var ids []string
	sh := New(ss)
	sh.SetReplayFetches(8)
	err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if !idsEqual(ids, "e00", "e01", "e02", "e03", "e04", "e05", "e06", "e07", "e08", "e09") {
		t.Fatalf("applied = %v", ids)
	}
	waitZero(t, ss)
	if n := ss.gets.Load(); n > 5+1+8 {
		t.Fatalf("Get calls = %d, want <= 14", n)
	}
}

func TestReplayCancelledContextStopsAndRestartSucceeds(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = 10 * time.Millisecond
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ss.setHook(func(name string) {
		if name == segK(6) {
			cancel()
		}
	})
	var ids []string
	sh := New(ss)
	err := sh.Replay(ctx, "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(ids) >= 40 {
		t.Fatalf("applied %d events, want strict prefix", len(ids))
	}
	for i, id := range ids {
		if want := fmt.Sprintf("e%02d", i); id != want {
			t.Fatalf("applied[%d] = %s, want %s", i, id, want)
		}
	}
	waitZero(t, ss)
	ss.setHook(nil)
	ids2 := runReplay(t, ss)
	if !idsEqual(ids2, wantAll()...) {
		t.Fatalf("second replay applied = %v", ids2)
	}
}

func TestReplayApplyErrorStopsFetching(t *testing.T) {
	sink := buildFixture(t)
	ss := newSlowSink(sink)
	for k := 0; k < 20; k++ {
		ss.delay[segK(k)] = 20 * time.Millisecond
	}
	diskFull := errors.New("disk full")
	var ids []string
	sh := New(ss)
	sh.SetReplayFetches(8)
	err := sh.Replay(context.Background(), "acme", func(e model.Event) error {
		ids = append(ids, e.Entity.EventID)
		if e.Entity.EventID == "e15" {
			return diskFull
		}
		return nil
	})
	if !errors.Is(err, diskFull) {
		t.Fatalf("err = %v, want disk full", err)
	}
	var want []string
	for i := 0; i <= 15; i++ {
		want = append(want, fmt.Sprintf("e%02d", i))
	}
	if !idsEqual(ids, want...) {
		t.Fatalf("applied = %v", ids)
	}
	waitZero(t, ss)
	if n := ss.gets.Load(); n > 7+1+8 {
		t.Fatalf("Get calls = %d, want <= 16", n)
	}
}

func TestSetReplayFetchesClamps(t *testing.T) {
	sh := New(nil)
	for _, c := range []struct{ in, want int }{{0, 1}, {-4, 1}, {16, 16}, {MaxReplayFetches + 1, MaxReplayFetches}} {
		sh.SetReplayFetches(c.in)
		if sh.prefetch != c.want {
			t.Errorf("SetReplayFetches(%d) = %d, want %d", c.in, sh.prefetch, c.want)
		}
	}
}
