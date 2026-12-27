package projection

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/toise-dev/toise/internal/model"
)

// TimeRangeReader streams the event log over an event-time range and reports the
// retention horizon. The store satisfies it. It is the slice of the store the
// as-of fold needs, kept narrow so MCP and GraphQL share one implementation.
type TimeRangeReader interface {
	ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error
	PruneHorizon() time.Time
}

// MaxPastGraphsPerRequest is the most past graphs a single request may retain.
const MaxPastGraphsPerRequest = 4

var (
	// pastGraphSem bounds graphs alive process-wide: retained graphs, not requests, consume memory.
	pastGraphSem = semaphore.NewWeighted(int64(maxPastGraphs()))
	// foldSem bounds concurrent rebuilds because scanning and applying events consumes CPU.
	foldSem = make(chan struct{}, maxFolds())
)

func maxPastGraphs() int {
	return max(MaxPastGraphsPerRequest, runtime.NumCPU()/2)
}

func maxFolds() int {
	return max(1, runtime.NumCPU()/2)
}

type pastLease struct {
	mu       sync.Mutex
	graphs   int
	held     bool
	released bool
}

type pastLeaseContextKey struct{}

// WithPastLease installs a lease that lets one request retain its past graphs
// until the request ends. graphs is how many past graphs the request may keep,
// clamped to [1, MaxPastGraphsPerRequest]. Callers that keep the graph returned
// by At until the end of a request wrap the request with it; the whole share is
// taken in one acquisition on the first At, so requests that never read the past
// never wait and two requests cannot each hold half of what they need. Every At
// under the same lease shares that portion, so a request cannot deadlock against
// itself. The returned function releases the share if held, is idempotent, and
// marks the lease released. It waits for any fold in progress under the lease to
// finish.
func WithPastLease(ctx context.Context, graphs int) (leased context.Context, release func()) {
	graphs = max(1, min(graphs, MaxPastGraphsPerRequest))
	lease := &pastLease{graphs: graphs}
	release = func() {
		lease.mu.Lock()
		defer lease.mu.Unlock()
		if lease.released {
			return
		}
		lease.released = true
		if lease.held {
			lease.held = false
			pastGraphSem.Release(int64(lease.graphs))
		}
	}
	return context.WithValue(ctx, pastLeaseContextKey{}, lease), release
}

func pastReadRefused(t time.Time, cause error) error {
	return fmt.Errorf("the graph as of %s was not read: other past-instant reads kept this one waiting until its time limit; retry in a few seconds, or ask for fewer instants per request: %w",
		t.UTC().Format(time.RFC3339), cause)
}

// At folds the event log into a graph as it was at t (inclusive,
// event-time): every event whose event_time is at or before t, applied in
// event-time order. It STREAMS off the time index and applies each event as it
// arrives — no intermediate slice — under ctx, so the caller's per-call budget
// bounds the cost. An instant before the retention horizon is refused outright:
// those events are pruned, and a silently partial graph would mislead worse than
// an error (#135). This is the single as-of service shared by the MCP and
// GraphQL read paths (#166).
//
// Requests for the same instant of the same log share one rebuilt graph: the
// first request folds and the others wait for its result. The fold lives as
// long as at least one request waits for it, so a request that gives up never
// costs the others their work. One graph is kept process-wide for at most one
// minute after its fold and served to later requests for the same instant. An
// event recorded in that minute with an earlier event time is missing from the
// shared answer until it expires. An instant less than a minute old is never
// shared: its events are still arriving. The returned graph is read only.
//
// Without a lease, At holds a share of one past graph only for the fold. A caller
// that keeps the returned graph until the end of a request must wrap the request
// with WithPastLease; the first At then takes the request's whole share, and all
// At calls under that lease share it until the request releases the lease.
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
			if err := acquirePast(ctx, int64(lease.graphs)); err != nil {
				return nil, pastReadRefused(t, ctx.Err())
			}
			lease.held = true
		}
	} else {
		if err := acquirePast(ctx, 1); err != nil {
			return nil, pastReadRefused(t, ctx.Err())
		}
		defer pastGraphSem.Release(1)
	}

	if rt := reflect.TypeOf(r); rt != nil && rt.Comparable() && time.Since(t) > pastShareTTL {
		g, err := sharedPast.graph(ctx, pastKey{reader: r, at: t.UnixNano()}, func(ctx context.Context, scanning *atomic.Bool) (*Graph, error) {
			return foldPast(ctx, r, t, scanning)
		})
		var waitErr *pastWaitError
		if errors.As(err, &waitErr) {
			if waitErr.scanning {
				return nil, pastRebuildTimedOut(t, waitErr.cause)
			}
			return nil, pastReadRefused(t, waitErr.cause)
		}
		return g, err
	}
	return foldPast(ctx, r, t, nil)
}

func pastRebuildTimedOut(t time.Time, cause error) error {
	return fmt.Errorf("the graph as of %s could not be rebuilt within this request's time limit, nothing was read: ask for fewer instants per request, or retry: %w",
		t.UTC().Format(time.RFC3339), cause)
}

func foldPast(ctx context.Context, r TimeRangeReader, t time.Time, scanning *atomic.Bool) (*Graph, error) {
	select {
	case foldSem <- struct{}{}:
		defer func() { <-foldSem }()
	case <-ctx.Done():
		return nil, pastReadRefused(t, ctx.Err())
	}
	if scanning != nil {
		scanning.Store(true)
	}

	g := New()
	g.past.enable()
	if err := r.ScanByTimeRange(ctx, time.Unix(0, 0), t.Add(time.Nanosecond), func(ev model.Event) error {
		g.Apply(ev)
		return nil
	}); err != nil {
		if ctx.Err() != nil {
			return nil, pastRebuildTimedOut(t, ctx.Err())
		}
		return nil, fmt.Errorf("folding events up to %s: %w", t.UTC().Format(time.RFC3339), err)
	}
	return g, nil
}
