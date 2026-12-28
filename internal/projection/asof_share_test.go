package projection

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

type countingReader struct {
	fakeTRReader
	scans atomic.Int64
	gate  chan struct{}
	fail  error
}

func (r *countingReader) ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error {
	r.scans.Add(1)
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if r.fail != nil {
		return r.fail
	}
	return r.fakeTRReader.ScanByTimeRange(ctx, start, end, fn)
}

func newCountingReader(events []timedEvent) *countingReader {
	return &countingReader{fakeTRReader: fakeTRReader{events: events}}
}

func resetPastShare(t *testing.T) {
	t.Helper()
	sharedPast.makeRoom()
	t.Cleanup(sharedPast.makeRoom)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func hostIDsInGraph(t *testing.T, g *Graph) []model.EntityID {
	t.Helper()
	var ids []model.EntityID
	after := ""
	for {
		page, next, _ := g.PageEntitiesByFingerprint(model.TypeHost, after, 200)
		for _, e := range page {
			ids = append(ids, e.ID)
		}
		after = next
		if after == "" {
			return ids
		}
	}
}

func TestPastPagesShareOneReplay(t *testing.T) {
	resetPastShare(t)
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	r := newCountingReader([]timedEvent{createdAt(at, "host-1", "host-1")})

	graphs := make([]*Graph, 5)
	for i := range graphs {
		g, err := At(context.Background(), r, at)
		if err != nil {
			t.Fatalf("At %d: %v", i, err)
		}
		graphs[i] = g
	}
	if got := r.scans.Load(); got != 1 {
		t.Fatalf("scans = %d, want 1", got)
	}
	for i := 1; i < len(graphs); i++ {
		if graphs[i] != graphs[0] {
			t.Fatalf("call %d returned a different graph pointer", i)
		}
	}
}

func TestPastGraphIsNeverSharedBetweenLogs(t *testing.T) {
	resetPastShare(t)
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	a := newCountingReader([]timedEvent{createdAt(at, "host-a", "host-a")})
	b := newCountingReader([]timedEvent{createdAt(at, "host-b", "host-b")})

	for round := 0; round < 3; round++ {
		ga, err := At(context.Background(), a, at)
		if err != nil {
			t.Fatalf("round %d, log A: %v", round, err)
		}
		gb, err := At(context.Background(), b, at)
		if err != nil {
			t.Fatalf("round %d, log B: %v", round, err)
		}
		idsA := hostIDsInGraph(t, ga)
		idsB := hostIDsInGraph(t, gb)
		if len(idsA) != 1 || idsA[0] != model.EntityID("host-a") {
			t.Fatalf("round %d: log A answer = %v, want only host-a", round, idsA)
		}
		if len(idsB) != 1 || idsB[0] != model.EntityID("host-b") {
			t.Fatalf("round %d: log B answer = %v, want only host-b", round, idsB)
		}
	}
}

func TestDifferentInstantsAreNotShared(t *testing.T) {
	resetPastShare(t)
	first := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	second := first.Add(time.Nanosecond)
	r := newCountingReader([]timedEvent{
		createdAt(first, "host-1", "host-1"),
		createdAt(second, "host-2", "host-2"),
	})

	g1, err := At(context.Background(), r, first)
	if err != nil {
		t.Fatalf("At first instant: %v", err)
	}
	if got := g1.EntityCount(); got != 1 {
		t.Fatalf("EntityCount at first instant = %d, want 1", got)
	}
	g2, err := At(context.Background(), r, second)
	if err != nil {
		t.Fatalf("At second instant: %v", err)
	}
	if got := g2.EntityCount(); got != 2 {
		t.Fatalf("EntityCount at second instant = %d, want 2", got)
	}
}

func TestConcurrentReadsOfOneInstantFoldOnce(t *testing.T) {
	resetPastShare(t)
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	gate := make(chan struct{})
	r := newCountingReader([]timedEvent{createdAt(at, "host-1", "host-1")})
	r.gate = gate

	n := min(4, maxPastGraphs())
	type result struct {
		graph *Graph
		err   error
	}
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			g, err := At(context.Background(), r, at)
			results <- result{graph: g, err: err}
		}()
	}
	waitFor(t, "the leader to reach the gate", func() bool { return r.scans.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	close(gate)

	var first *Graph
	for i := 0; i < n; i++ {
		res := <-results
		if res.err != nil {
			t.Fatalf("read %d failed: %v", i, res.err)
		}
		if first == nil {
			first = res.graph
		} else if res.graph != first {
			t.Fatalf("read %d returned a different graph pointer", i)
		}
	}
	if got := r.scans.Load(); got != 1 {
		t.Fatalf("scans = %d, want 1", got)
	}
}

func TestCanceledLeaderDoesNotFailItsFollowers(t *testing.T) {
	resetPastShare(t)
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	gate := make(chan struct{})
	r := newCountingReader([]timedEvent{createdAt(at, "host-1", "host-1")})
	r.gate = gate

	ctx, cancel := context.WithCancel(context.Background())
	leaderResult := make(chan error, 1)
	go func() {
		_, err := At(ctx, r, at)
		leaderResult <- err
	}()
	waitFor(t, "the leader to reach the gate", func() bool { return r.scans.Load() == 1 })

	type result struct {
		graph *Graph
		err   error
	}
	followerResult := make(chan result, 1)
	go func() {
		g, err := At(context.Background(), r, at)
		followerResult <- result{graph: g, err: err}
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	leaderErr := <-leaderResult
	if leaderErr == nil {
		t.Fatal("the canceled leader unexpectedly succeeded")
	}
	if !errors.Is(leaderErr, context.Canceled) {
		t.Fatalf("leader error = %v, want one wrapping context.Canceled", leaderErr)
	}

	close(gate)
	res := <-followerResult
	if res.err != nil {
		t.Fatalf("follower failed: %v", res.err)
	}
	if res.graph == nil {
		t.Fatal("follower got a nil graph")
	}
	if got := r.scans.Load(); got != 1 {
		t.Fatalf("scans = %d, want 1", got)
	}
}

func TestFailedFoldIsNotKept(t *testing.T) {
	resetPastShare(t)
	at := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	r := newCountingReader([]timedEvent{createdAt(at, "host-1", "host-1")})
	r.fail = errors.New("scan exploded")

	if _, err := At(context.Background(), r, at); err == nil {
		t.Fatal("At with a failing scan unexpectedly succeeded")
	}
	r.fail = nil
	if _, err := At(context.Background(), r, at); err != nil {
		t.Fatalf("At after clearing the failure: %v", err)
	}
	if got := r.scans.Load(); got != 2 {
		t.Fatalf("scans = %d, want 2", got)
	}
}

func TestRecentInstantIsNeverShared(t *testing.T) {
	resetPastShare(t)
	at := time.Now().Add(-time.Second)
	r := newCountingReader(nil)

	for i := 0; i < 2; i++ {
		if _, err := At(context.Background(), r, at); err != nil {
			t.Fatalf("At %d: %v", i, err)
		}
	}
	if got := r.scans.Load(); got != 2 {
		t.Fatalf("scans = %d, want 2", got)
	}
	sharedPast.mu.Lock()
	idle := sharedPast.idle
	sharedPast.mu.Unlock()
	if idle != nil {
		t.Fatal("a recent instant left a kept graph behind")
	}
}

func TestKeptGraphNeverMakesARequestWait(t *testing.T) {
	resetPastShare(t)
	at := time.Now().Add(-time.Hour)
	r := newCountingReader(nil)
	if _, err := At(context.Background(), r, at); err != nil {
		t.Fatalf("At: %v", err)
	}
	sharedPast.mu.Lock()
	idle := sharedPast.idle
	sharedPast.mu.Unlock()
	if idle == nil {
		t.Fatal("no kept graph after reading an old instant")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := acquirePast(ctx, int64(maxPastGraphs())); err != nil {
		t.Fatalf("taking every unit with a kept graph present: %v", err)
	}
	sharedPast.mu.Lock()
	idle = sharedPast.idle
	sharedPast.mu.Unlock()
	if idle != nil {
		t.Fatal("the kept graph survived a full acquisition")
	}
	pastGraphSem.Release(int64(maxPastGraphs()))
}

func TestKeptGraphStaysInsideTheBound(t *testing.T) {
	resetPastShare(t)
	base := time.Now().Add(-2 * time.Hour)
	r := newCountingReader(nil)

	reads := maxPastGraphs() + 3
	for i := 0; i < reads; i++ {
		if _, err := At(context.Background(), r, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatalf("At instant %d: %v", i, err)
		}
	}
	if got := r.scans.Load(); got != int64(reads) {
		t.Fatalf("scans = %d, want %d", got, reads)
	}

	take := int64(maxPastGraphs()) - 1
	if !pastGraphSem.TryAcquire(take) {
		t.Fatalf("could not take %d units; the kept graph is outside the bound", take)
	}
	if pastGraphSem.TryAcquire(1) {
		pastGraphSem.Release(1)
		t.Fatalf("took one unit beyond the bound of %d", maxPastGraphs())
	}
	pastGraphSem.Release(take)
}

func TestExpiredGraphGivesItsShareBack(t *testing.T) {
	resetPastShare(t)
	at := time.Now().Add(-time.Hour)
	r := newCountingReader([]timedEvent{createdAt(at, "host-1", "host-1")})

	if _, err := At(context.Background(), r, at); err != nil {
		t.Fatalf("At: %v", err)
	}
	sharedPast.mu.Lock()
	idle := sharedPast.idle
	sharedPast.mu.Unlock()
	if idle == nil {
		t.Fatal("no kept graph after the first read")
	}
	sharedPast.drop(idle)
	sharedPast.drop(idle)

	if !pastGraphSem.TryAcquire(int64(maxPastGraphs())) {
		t.Fatal("the dropped graph did not give its unit back")
	}
	pastGraphSem.Release(int64(maxPastGraphs()))

	if _, err := At(context.Background(), r, at); err != nil {
		t.Fatalf("At after expiry: %v", err)
	}
	if got := r.scans.Load(); got != 2 {
		t.Fatalf("scans = %d, want 2", got)
	}
}

func TestSharedAnswerEqualsADirectRead(t *testing.T) {
	resetPastShare(t)
	at := time.Now().Add(-time.Hour)
	events := make([]timedEvent, 0, 450)
	for i := 0; i < 450; i++ {
		id := model.EntityID(fmt.Sprintf("host-%d", i))
		events = append(events, createdAt(at, id, fmt.Sprintf("h%d", i)))
	}
	shared := newCountingReader(events)
	direct := fakeTRReader{events: events}

	readPages := func(r TimeRangeReader) []model.EntityID {
		var ids []model.EntityID
		after := ""
		for {
			g, err := At(context.Background(), r, at)
			if err != nil {
				t.Fatalf("At: %v", err)
			}
			page, next, _ := g.PageEntitiesByFingerprint(model.TypeHost, after, 200)
			for _, e := range page {
				ids = append(ids, e.ID)
			}
			after = next
			if after == "" {
				return ids
			}
		}
	}

	sharedIDs := readPages(shared)
	directIDs := readPages(direct)

	if got := shared.scans.Load(); got != 1 {
		t.Fatalf("shared scans = %d, want 1", got)
	}
	if len(sharedIDs) != 450 {
		t.Fatalf("shared answer has %d entities, want 450", len(sharedIDs))
	}
	if len(directIDs) != len(sharedIDs) {
		t.Fatalf("direct answer has %d entities, shared has %d", len(directIDs), len(sharedIDs))
	}
	for i := range sharedIDs {
		if sharedIDs[i] != directIDs[i] {
			t.Fatalf("entity %d: shared %q, direct %q", i, sharedIDs[i], directIDs[i])
		}
	}
}

func benchmarkLog(b *testing.B) []timedEvent {
	b.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const total = 200000
	const hosts = 5000
	events := make([]timedEvent, 0, total)
	ids := make([]model.EntityID, hosts)
	for i := 0; i < hosts; i++ {
		ids[i] = model.EntityID(fmt.Sprintf("host-%d", i))
		events = append(events, createdAt(base.Add(time.Duration(len(events))*time.Second), ids[i], fmt.Sprintf("h%d", i)))
	}
	for i := 0; len(events) < total; i++ {
		at := base.Add(time.Duration(len(events)) * time.Second)
		ev := createdAt(at, ids[i%hosts], fmt.Sprintf("h%d", i%hosts)).ev
		ev.Entity.ChangeType = model.EntityAttributeUpdated
		ev.Entity.Entity.Attributes = []model.KeyValue{kv("note", fmt.Sprintf("update-%d", i))}
		events = append(events, timedEvent{at: at, ev: ev})
	}
	return events
}

func readHostsByPages(tb testing.TB, r TimeRangeReader, at time.Time) int {
	tb.Helper()
	pages := 0
	after := ""
	for {
		g, err := At(context.Background(), r, at)
		if err != nil {
			tb.Fatalf("At: %v", err)
		}
		_, next, _ := g.PageEntitiesByFingerprint(model.TypeHost, after, 200)
		pages++
		after = next
		if after == "" {
			return pages
		}
	}
}

func BenchmarkPastPages(b *testing.B) {
	events := benchmarkLog(b)
	last := events[len(events)-1].at

	b.Run("direct", func(b *testing.B) {
		r := fakeTRReader{events: events}
		pages := 0
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pages += readHostsByPages(b, r, last)
		}
		b.ReportMetric(float64(pages)/float64(b.N), "pages/op")
	})

	b.Run("shared", func(b *testing.B) {
		pages := 0
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			sharedPast.makeRoom()
			r := newCountingReader(events)
			pages += readHostsByPages(b, r, last)
		}
		b.ReportMetric(float64(pages)/float64(b.N), "pages/op")
	})
}
