package projection

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// TimeRangeReader streams the event log over an event-time range and reports the
// retention horizon. The store satisfies it. It is the slice of the store the
// as-of fold needs, kept narrow so MCP and GraphQL share one implementation.
type TimeRangeReader interface {
	ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error
	PruneHorizon() time.Time
}

// asOfSem bounds the requests holding past graphs across the whole process
// (every tenant and read surface), because retained graphs, not fold CPU, are
// what exhausts memory. The live-graph reads are unaffected.
var asOfSem = make(chan struct{}, maxPastReaders())

func maxPastReaders() int {
	return max(1, runtime.NumCPU()/8)
}

type pastLease struct {
	mu       sync.Mutex
	held     bool
	released bool
}

type pastLeaseContextKey struct{}

// WithPastLease installs a lease that lets one request retain its past graphs
// until the request ends. Callers that keep the graph returned by At until the
// end of a request wrap the request with it; the slot is taken on the first At,
// so requests that never read the past never wait; every At under the same
// lease shares the one slot, so a request cannot deadlock against itself. The
// returned function releases the slot if held, is idempotent, and marks the
// lease released. It waits for any fold in progress under the lease to finish.
func WithPastLease(ctx context.Context) (leased context.Context, release func()) {
	lease := &pastLease{}
	release = func() {
		lease.mu.Lock()
		defer lease.mu.Unlock()
		if lease.released {
			return
		}
		lease.released = true
		if lease.held {
			lease.held = false
			<-asOfSem
		}
	}
	return context.WithValue(ctx, pastLeaseContextKey{}, lease), release
}

func pastReadRefused(t time.Time, cause error) error {
	return fmt.Errorf("the graph as of %s was not read: other past-instant reads kept this one waiting until its time limit; retry in a few seconds, or ask for fewer instants per request: %w",
		t.UTC().Format(time.RFC3339), cause)
}

// At folds the event log into a fresh graph as it was at t (inclusive,
// event-time): every event whose event_time is at or before t, applied in
// event-time order. It STREAMS off the time index and applies each event as it
// arrives — no intermediate slice — under ctx, so the caller's per-call budget
// bounds the cost. An instant before the retention horizon is refused outright:
// those events are pruned, and a silently partial graph would mislead worse than
// an error (#135). This is the single as-of service shared by the MCP and
// GraphQL read paths (#166).
//
// Without a lease, At holds its process-wide slot only for the fold. A caller
// that keeps the returned graph until the end of a request must wrap the request
// with WithPastLease; the first At then takes the slot, and all At calls under
// that lease share it until the request releases the lease.
func At(ctx context.Context, r TimeRangeReader, t time.Time) (*Graph, error) {
	if h := r.PruneHorizon(); !h.IsZero() && t.Before(h) {
		return nil, fmt.Errorf("as-of %s is before the retention horizon %s: events that old have been pruned; query at or after the horizon",
			t.UTC().Format(time.RFC3339), h.UTC().Format(time.RFC3339))
	}

	if lease, ok := ctx.Value(pastLeaseContextKey{}).(*pastLease); ok {
		lease.mu.Lock()
		defer lease.mu.Unlock()
		if lease.released {
			return nil, errors.New("as-of read after its request ended")
		}
		if !lease.held {
			select {
			case asOfSem <- struct{}{}:
				lease.held = true
			case <-ctx.Done():
				return nil, pastReadRefused(t, ctx.Err())
			}
		}
	} else {
		select {
		case asOfSem <- struct{}{}:
			defer func() { <-asOfSem }()
		case <-ctx.Done():
			return nil, pastReadRefused(t, ctx.Err())
		}
	}

	g := New()
	g.past.enable()
	if err := r.ScanByTimeRange(ctx, time.Unix(0, 0), t.Add(time.Nanosecond), func(ev model.Event) error {
		g.Apply(ev)
		return nil
	}); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("the graph as of %s could not be rebuilt within this request's time limit, nothing was read: ask for fewer instants per request, or retry: %w",
				t.UTC().Format(time.RFC3339), ctx.Err())
		}
		return nil, fmt.Errorf("folding events up to %s: %w", t.UTC().Format(time.RFC3339), err)
	}
	return g, nil
}
