package projection

import (
	"context"
	"sync"
	"time"
)

// pastShareTTL is how long the one kept past graph outlives its fold. Reads do
// not extend it: an event recorded during the window with an earlier event time
// would otherwise be missing from the shared answer indefinitely.
const pastShareTTL = time.Minute

// pastKey identifies one instant of one tenant's log. The reader is part of the
// key so two tenants never share a graph.
type pastKey struct {
	reader TimeRangeReader
	at     int64
}

type pastFold struct {
	done  chan struct{}
	graph *Graph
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
}

var sharedPast = newPastShare()

func newPastShare() *pastShare {
	return &pastShare{folding: make(map[pastKey]*pastFold)}
}

// graph returns the graph for key, running fold in this request if no other
// request is already folding it.
func (s *pastShare) graph(ctx context.Context, key pastKey, fold func() (*Graph, error)) (*Graph, error) {
	for {
		s.mu.Lock()
		if s.idle != nil && s.idle.key == key {
			g := s.idle.graph
			s.mu.Unlock()
			return g, nil
		}
		if f, ok := s.folding[key]; ok {
			s.mu.Unlock()
			select {
			case <-f.done:
				if f.graph != nil {
					return f.graph, nil
				}
				// The leader failed or was canceled; this request folds next.
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			continue
		}
		f := &pastFold{done: make(chan struct{})}
		s.folding[key] = f
		s.mu.Unlock()
		return s.lead(key, f, fold)
	}
}

func (s *pastShare) lead(key pastKey, f *pastFold, fold func() (*Graph, error)) (*Graph, error) {
	var g *Graph
	var err error
	defer func() {
		s.mu.Lock()
		delete(s.folding, key)
		if g != nil {
			s.keep(key, g)
		}
		f.graph = g
		s.mu.Unlock()
		close(f.done)
	}()
	g, err = fold()
	return g, err
}

// keep requires s.mu. An existing idle graph gives up its semaphore unit to the
// new one so the total bound is never exceeded.
func (s *pastShare) keep(key pastKey, g *Graph) {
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

// acquirePast takes n units, first dropping the kept past graph so a kept graph
// never makes a request wait or fail.
func acquirePast(ctx context.Context, n int64) error {
	if pastGraphSem.TryAcquire(n) {
		return nil
	}
	sharedPast.makeRoom()
	return pastGraphSem.Acquire(ctx, n)
}
