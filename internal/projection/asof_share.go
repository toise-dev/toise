package projection

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

// pastShareTTL is how long the one kept past graph outlives its fold. Reads do
// not extend it: an event recorded during the window with an earlier event time
// would otherwise be missing from the shared answer indefinitely.
const pastShareTTL = time.Minute

var errPastFoldPanicked = errors.New("rebuilding the past graph failed on an internal error; the server log has the details")

// pastKey identifies one instant of one tenant's log. The reader is part of the
// key so two tenants never share a graph.
type pastKey struct {
	reader TimeRangeReader
	at     int64
}

type pastFold struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	scanning atomic.Bool
	graph    *Graph
	err      error
}

// pastWaitError reports that the caller's own context ended while it was
// waiting for or running a shared fold; the fold itself may still be running.
type pastWaitError struct {
	scanning bool
	cause    error
}

func (e *pastWaitError) Error() string {
	return "waiting for the shared fold of a past graph: " + e.cause.Error()
}

func (e *pastWaitError) Unwrap() error {
	return e.cause
}

// idlePast holds exactly one unit of pastGraphSem so kept graphs stay inside
// the process-wide bound.
type idlePast struct {
	key   pastKey
	graph *Graph
	timer *time.Timer
}

type pastShare struct {
	mu      sync.Mutex
	folding map[pastKey]*pastFold
	idle    *idlePast
	// claims counts requests taking the kept graph's place: keep must not take
	// it back before they have it.
	claims int
}

var sharedPast = newPastShare()

func newPastShare() *pastShare {
	return &pastShare{folding: make(map[pastKey]*pastFold)}
}

// graph returns the graph for key. A fold runs in its own goroutine and lives
// as long as at least one request waits for it; a caller whose context ends
// stops paying for the fold only when it is the last waiter.
func (s *pastShare) graph(ctx context.Context, key pastKey, fold func(ctx context.Context, scanning *atomic.Bool) (*Graph, error)) (*Graph, error) {
	if err := ctx.Err(); err != nil {
		return nil, &pastWaitError{cause: err}
	}
	s.mu.Lock()
	if s.idle != nil && s.idle.key == key {
		g := s.idle.graph
		s.mu.Unlock()
		return g, nil
	}
	f, ok := s.folding[key]
	if !ok {
		// WithoutCancel: the fold must outlive any single waiter's context.
		foldCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &pastFold{done: make(chan struct{}), cancel: cancel}
		s.folding[key] = f
		go s.run(foldCtx, key, f, fold)
	}
	f.waiters++
	s.mu.Unlock()

	select {
	case <-f.done:
		s.mu.Lock()
		f.waiters--
		s.mu.Unlock()
		return f.graph, f.err
	case <-ctx.Done():
		s.leave(key, f)
		return nil, &pastWaitError{scanning: f.scanning.Load(), cause: ctx.Err()}
	}
}

// leave removes one waiter. The last waiter cancels the fold and then holds
// its semaphore units until the fold has really stopped, so the memory bound
// still covers the graph being built.
func (s *pastShare) leave(key pastKey, f *pastFold) {
	s.mu.Lock()
	f.waiters--
	if f.waiters > 0 {
		s.mu.Unlock()
		return
	}
	if s.folding[key] == f {
		delete(s.folding, key)
	}
	f.cancel()
	s.mu.Unlock()
	<-f.done
}

func (s *pastShare) run(ctx context.Context, key pastKey, f *pastFold, fold func(ctx context.Context, scanning *atomic.Bool) (*Graph, error)) {
	var g *Graph
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				g = nil
				err = errPastFoldPanicked
				slog.Default().Error("rebuilding a past graph panicked",
					"at", time.Unix(0, key.at).UTC(),
					"panic", fmt.Sprint(p),
					"stack", string(debug.Stack()),
				)
			}
		}()
		g, err = fold(ctx, &f.scanning)
	}()
	s.mu.Lock()
	if s.folding[key] == f {
		delete(s.folding, key)
		if err == nil {
			s.keep(key, g)
		}
	}
	f.graph = g
	f.err = err
	s.mu.Unlock()
	f.cancel()
	close(f.done)
}

// keep requires s.mu. An existing idle graph gives up its semaphore unit to the
// new one so the total bound is never exceeded.
func (s *pastShare) keep(key pastKey, g *Graph) {
	if s.claims > 0 {
		return
	}
	if s.idle != nil {
		s.idle.timer.Stop()
	} else if !pastGraphSem.TryAcquire(1) {
		return
	}
	idle := &idlePast{key: key, graph: g}
	idle.timer = time.AfterFunc(pastShareTTL, func() { s.drop(idle) })
	s.idle = idle
}

func (s *pastShare) drop(idle *idlePast) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle != idle {
		return
	}
	s.idle = nil
	pastGraphSem.Release(1)
}

func (s *pastShare) makeRoom() {
	s.mu.Lock()
	idle := s.idle
	s.idle = nil
	s.mu.Unlock()
	if idle != nil {
		idle.timer.Stop()
		pastGraphSem.Release(1)
	}
}

func (s *pastShare) claim(n int) {
	s.mu.Lock()
	s.claims += n
	s.mu.Unlock()
}

// acquirePast takes n units, first dropping the kept past graph so a kept graph
// never makes a request wait or fail.
func acquirePast(ctx context.Context, n int64) error {
	if pastGraphSem.TryAcquire(n) {
		return nil
	}
	sharedPast.claim(1)
	defer sharedPast.claim(-1)
	sharedPast.makeRoom()
	return pastGraphSem.Acquire(ctx, n)
}
