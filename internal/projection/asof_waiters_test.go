package projection

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

var asofBase = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func TestNoWaiterOutlivesItsOwnDeadline(t *testing.T) {
	resetPastShare(t)
	reader := newCountingReader([]timedEvent{createdAt(asofBase.Add(time.Second), "host-1", "h-1")})
	reader.gate = make(chan struct{})

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()

	leaderErr := make(chan error, 1)
	go func() {
		_, err := At(leaderCtx, reader, asofBase.Add(time.Hour))
		leaderErr <- err
	}()

	waitFor(t, "leader started scanning", func() bool {
		return reader.scans.Load() == 1
	})

	followerErrs := make(chan error, 2)
	for _, timeout := range []time.Duration{300 * time.Millisecond, 400 * time.Millisecond} {
		go func(d time.Duration) {
			ctx, cancel := context.WithTimeout(context.Background(), d)
			defer cancel()
			start := time.Now()
			_, err := At(ctx, reader, asofBase.Add(time.Hour))
			elapsed := time.Since(start)
			if elapsed > d+time.Second {
				followerErrs <- errors.New("follower outlived its deadline: " + elapsed.String())
				return
			}
			followerErrs <- err
		}(timeout)
	}

	survivorErr := make(chan error, 1)
	go func() {
		_, err := At(context.Background(), reader, asofBase.Add(time.Hour))
		survivorErr <- err
	}()

	waitFor(t, "four waiters on one fold", func() bool {
		sharedPast.mu.Lock()
		defer sharedPast.mu.Unlock()
		for _, f := range sharedPast.folding {
			return f.waiters == 4
		}
		return false
	})
	cancelLeader()
	select {
	case err := <-leaderErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("leader error = %v, want Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not return after cancel")
	}

	for i := 0; i < 2; i++ {
		select {
		case err := <-followerErrs:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("follower error = %v, want DeadlineExceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed follower did not return")
		}
	}

	if got := reader.scans.Load(); got != 1 {
		t.Fatalf("scans = %d, want 1", got)
	}

	close(reader.gate)
	select {
	case err := <-survivorErr:
		if err != nil {
			t.Fatalf("survivor error = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("survivor did not finish")
	}
	if got := reader.scans.Load(); got != 1 {
		t.Fatalf("scans after gate = %d, want 1", got)
	}
}

func TestLastWaiterStopsTheFold(t *testing.T) {
	resetPastShare(t)
	reader := newCountingReader([]timedEvent{createdAt(asofBase.Add(time.Second), "host-1", "h-1")})
	reader.gate = make(chan struct{})
	defer close(reader.gate)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := At(ctx, reader, asofBase.Add(time.Hour))
			errs <- err
		}()
	}

	waitFor(t, "one fold with two waiters", func() bool {
		sharedPast.mu.Lock()
		defer sharedPast.mu.Unlock()
		if len(sharedPast.folding) != 1 {
			return false
		}
		for _, f := range sharedPast.folding {
			return f.waiters == 2
		}
		return false
	})

	cancel()
	wg.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error = %v, want Canceled", err)
		}
	}

	waitFor(t, "fold removed", func() bool {
		sharedPast.mu.Lock()
		defer sharedPast.mu.Unlock()
		return len(sharedPast.folding) == 0 && sharedPast.idle == nil
	})

	if !pastGraphSem.TryAcquire(int64(maxPastGraphs())) {
		t.Fatal("semaphore units not all free")
	}
	pastGraphSem.Release(int64(maxPastGraphs()))
}

type panickingReader struct{ calls int }

func (p *panickingReader) ScanByTimeRange(_ context.Context, _, _ time.Time, _ func(model.Event) error) error {
	p.calls++
	panic("boom")
}

func (p *panickingReader) PruneHorizon() time.Time { return time.Time{} }

func TestPanickingFoldIsAnError(t *testing.T) {
	resetPastShare(t)

	_, err := At(context.Background(), &panickingReader{}, asofBase.Add(time.Hour))
	if !errors.Is(err, errPastFoldPanicked) {
		t.Fatalf("err = %v, want errPastFoldPanicked", err)
	}

	sharedPast.mu.Lock()
	folds := len(sharedPast.folding)
	idle := sharedPast.idle
	sharedPast.mu.Unlock()
	if folds != 0 || idle != nil {
		t.Fatalf("folding = %d, idle = %v, want empty", folds, idle)
	}

	if !pastGraphSem.TryAcquire(int64(maxPastGraphs())) {
		t.Fatal("semaphore units not all free")
	}
	pastGraphSem.Release(int64(maxPastGraphs()))
}

func TestAFoldDoesNotKeepAGraphInAClaimedPlace(t *testing.T) {
	resetPastShare(t)
	reader := newCountingReader([]timedEvent{createdAt(asofBase, "host-1", "h-1")})

	sharedPast.claim(1)
	_, err := At(context.Background(), reader, asofBase)
	sharedPast.claim(-1)
	if err != nil {
		t.Fatal(err)
	}

	sharedPast.mu.Lock()
	idle := sharedPast.idle
	sharedPast.mu.Unlock()
	if idle != nil {
		t.Fatal("a graph was kept while a request was waiting for its place")
	}
}

func TestPanickingFoldIsLoggedAndHidden(t *testing.T) {
	resetPastShare(t)
	var logBuf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	_, err := sharedPast.graph(context.Background(), pastKey{reader: nil, at: 1},
		func(ctx context.Context, scanning *atomic.Bool) (*Graph, error) {
			panic("secret-value")
		})
	if !errors.Is(err, errPastFoldPanicked) {
		t.Fatalf("err = %v, want errPastFoldPanicked", err)
	}
	if strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("error leaks the panic value: %v", err)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "secret-value") {
		t.Fatalf("log does not contain the panic value: %s", logged)
	}
	if !strings.Contains(logged, "TestPanickingFoldIsLoggedAndHidden") {
		t.Fatalf("log stack does not contain the test function name: %s", logged)
	}
}
