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

func leaseHoldSlot(t *testing.T) func() {
	t.Helper()
	ctx, release := WithPastLease(context.Background())
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At while taking a lease slot: %v", err)
	}
	return release
}

func leaseHoldAllSlots(t *testing.T) []func() {
	t.Helper()
	releases := make([]func(), 0, maxPastReaders())
	for range maxPastReaders() {
		releases = append(releases, leaseHoldSlot(t))
	}
	return releases
}

func TestPastLeaseHoldsItsSlotAfterTheFold(t *testing.T) {
	releases := leaseHoldAllSlots(t)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("At with every slot held returned %v, want context.DeadlineExceeded", err)
	}

	releases[0]()
	if _, err := At(context.Background(), leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At after one release: %v", err)
	}
}

func TestPastLeaseIsSharedWithinARequest(t *testing.T) {
	ctx, release := WithPastLease(context.Background())
	t.Cleanup(release)
	for range maxPastReaders() - 1 {
		leaseHoldSlot(t)
	}

	for i := range 4 {
		if _, err := At(ctx, leaseRangeReader{}, time.Unix(int64(i+1), 0)); err != nil {
			t.Fatalf("At call %d under a shared lease: %v", i+1, err)
		}
	}
}

func TestAtWithoutLeaseReleasesAfterTheFold(t *testing.T) {
	for i := range maxPastReaders() + 3 {
		if _, err := At(context.Background(), leaseRangeReader{}, time.Unix(int64(i+1), 0)); err != nil {
			t.Fatalf("At call %d without a lease: %v", i+1, err)
		}
	}
}

func TestPastLeaseReleaseIsIdempotent(t *testing.T) {
	ctx, release := WithPastLease(context.Background())
	t.Cleanup(release)
	if _, err := At(ctx, leaseRangeReader{}, time.Unix(1, 0)); err != nil {
		t.Fatalf("At before release: %v", err)
	}
	release()
	release()

	leaseHoldAllSlots(t)

	extraCtx, extraRelease := WithPastLease(context.Background())
	t.Cleanup(extraRelease)
	waitCtx, cancel := context.WithTimeout(extraCtx, 50*time.Millisecond)
	defer cancel()
	if _, err := At(waitCtx, leaseRangeReader{}, time.Unix(2, 0)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("At beyond capacity returned %v, want context.DeadlineExceeded", err)
	}
}

func TestAtAfterReleaseFails(t *testing.T) {
	ctx, release := WithPastLease(context.Background())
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
	leaseHoldAllSlots(t)

	_, release := WithPastLease(context.Background())
	t.Cleanup(release)
	release()
}
