package projection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

type leaseRangeReader struct {
	unblock chan struct{}
}

func (r leaseRangeReader) ScanByTimeRange(ctx context.Context, _, _ time.Time, _ func(model.Event) error) error {
	if r.unblock == nil {
		return nil
	}
	select {
	case <-r.unblock:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (leaseRangeReader) PruneHorizon() time.Time {
	return time.Time{}
}

func leaseHoldGraph(t *testing.T) func() {
	t.Helper()
	ctx, release := WithPastLease(context.Background(), 1)
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At while taking a lease share: %v", err)
	}
	return release
}

func leaseHoldAllGraphs(t *testing.T) []func() {
	t.Helper()
	releases := make([]func(), 0, maxPastGraphs())
	for range maxPastGraphs() {
		releases = append(releases, leaseHoldGraph(t))
	}
	return releases
}

func TestPastLeaseHoldsItsShareAfterTheFold(t *testing.T) {
	releases := leaseHoldAllGraphs(t)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("At with every graph share held returned %v, want context.DeadlineExceeded", err)
	}

	releases[0]()
	if _, err := At(context.Background(), leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At after one release: %v", err)
	}
}

func TestPastLeaseIsSharedWithinARequest(t *testing.T) {
	ctx, release := WithPastLease(context.Background(), MaxPastGraphsPerRequest)
	t.Cleanup(release)
	for range maxPastGraphs() - MaxPastGraphsPerRequest {
		leaseHoldGraph(t)
	}

	for i := range MaxPastGraphsPerRequest {
		if _, err := At(ctx, leaseRangeReader{}, time.Unix(int64(i+1), 0)); err != nil {
			t.Fatalf("At call %d under a shared lease: %v", i+1, err)
		}
	}
}

func TestAtWithoutLeaseReleasesAfterTheFold(t *testing.T) {
	for i := range maxPastGraphs() + 3 {
		if _, err := At(context.Background(), leaseRangeReader{}, time.Unix(int64(i+1), 0)); err != nil {
			t.Fatalf("At call %d without a lease: %v", i+1, err)
		}
	}
}

func TestPastLeaseReleaseIsIdempotent(t *testing.T) {
	ctx, release := WithPastLease(context.Background(), 1)
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At before release: %v", err)
	}
	release()
	release()

	leaseHoldAllGraphs(t)

	extraCtx, extraRelease := WithPastLease(context.Background(), 1)
	t.Cleanup(extraRelease)
	waitCtx, cancel := context.WithTimeout(extraCtx, 50*time.Millisecond)
	defer cancel()
	if _, err := At(waitCtx, leaseRangeReader{}, time.Unix(2, 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("At beyond capacity returned %v, want context.DeadlineExceeded", err)
	}
}

func TestAtAfterReleaseFails(t *testing.T) {
	ctx, release := WithPastLease(context.Background(), 1)
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At before release: %v", err)
	}
	release()

	if _, err := At(ctx, leaseRangeReader{}, time.Unix(2, 0)); err == nil || err.Error() != "as-of read after its request ended" {
		t.Fatalf("At after release returned %v, want as-of read after its request ended", err)
	}
}

func TestLiveRequestNeverWaits(t *testing.T) {
	leaseHoldAllGraphs(t)

	_, release := WithPastLease(context.Background(), 1)
	t.Cleanup(release)
	release()
}

func TestPastLeaseWeighsItsGraphs(t *testing.T) {
	for range maxPastGraphs() - 3 {
		leaseHoldGraph(t)
	}

	weightedCtx, weightedRelease := WithPastLease(context.Background(), MaxPastGraphsPerRequest)
	t.Cleanup(weightedRelease)
	waitCtx, cancel := context.WithTimeout(weightedCtx, 50*time.Millisecond)
	defer cancel()
	if _, err := At(waitCtx, leaseRangeReader{}, time.Unix(1, 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("At with a four-graph lease and three graphs available returned %v, want context.DeadlineExceeded", err)
	}

	freshCtx, freshRelease := WithPastLease(context.Background(), 1)
	t.Cleanup(freshRelease)
	if _, err := At(freshCtx, leaseRangeReader{}, time.Unix(2, 0)); err != nil {
		t.Fatalf("At with a fresh one-graph lease: %v", err)
	}
}

func TestSingleInstantRequestsRunTogether(t *testing.T) {
	leases := make([]context.Context, 0, MaxPastGraphsPerRequest)
	for range MaxPastGraphsPerRequest {
		ctx, release := WithPastLease(context.Background(), 1)
		t.Cleanup(release)
		leases = append(leases, ctx)
	}

	for i, ctx := range leases {
		if _, err := At(ctx, leaseRangeReader{}, time.Unix(int64(i+1), 0)); err != nil {
			t.Fatalf("At for single-instant request %d: %v", i+1, err)
		}
	}
}

func TestPastLeaseClampsItsShare(t *testing.T) {
	ctx, release := WithPastLease(context.Background(), 100)
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At with an excessive requested share on an idle process: %v", err)
	}
}
