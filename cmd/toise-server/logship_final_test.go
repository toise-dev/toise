package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/logship"
)

type fakeTailShipper struct {
	behaviors map[string]func(ctx context.Context) (int, error)
	calls     []string
}

func (f *fakeTailShipper) Ship(ctx context.Context, tenant string, _ logship.EventSource) (int, error) {
	f.calls = append(f.calls, tenant)
	if b, ok := f.behaviors[tenant]; ok {
		return b(ctx)
	}
	return 0, nil
}

func (f *fakeTailShipper) called(tenant string) bool {
	return slices.Contains(f.calls, tenant)
}

func returnN(n int) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return n, nil }
}

func returnErr(err error) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return 0, err }
}

func blockUntilDone(ctx context.Context) (int, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestShipFinalTailsShipsEveryTenant(t *testing.T) {
	sh := &fakeTailShipper{behaviors: map[string]func(context.Context) (int, error){
		"acme":   returnN(2),
		"idle":   returnN(0),
		"globex": returnN(5),
	}}
	targets := []shipTarget{{Tenant: "acme"}, {Tenant: "idle"}, {Tenant: "globex"}}

	var shippedTenants []string
	shipped, skipped := shipFinalTails(sh, targets, time.Second, discardLogger(), func(tenant string, _ int) {
		shippedTenants = append(shippedTenants, tenant)
	})

	if shipped != 7 {
		t.Fatalf("shipped = %d, want 7", shipped)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v, want empty", skipped)
	}
	if want := []string{"acme", "globex"}; !slices.Equal(shippedTenants, want) {
		t.Fatalf("onShipped tenants = %v, want %v", shippedTenants, want)
	}
	if !sh.called("idle") {
		t.Fatal("Ship was not called for idle tenant")
	}
}

func TestShipFinalTailsBoundedByTimeout(t *testing.T) {
	sh := &fakeTailShipper{behaviors: map[string]func(context.Context) (int, error){
		"first":  blockUntilDone,
		"second": returnN(1),
	}}
	targets := []shipTarget{{Tenant: "first"}, {Tenant: "second"}}

	start := time.Now()
	shipped, skipped := shipFinalTails(sh, targets, 50*time.Millisecond, discardLogger(), nil)
	elapsed := time.Since(start)

	if elapsed > 2*time.Second {
		t.Fatalf("shipFinalTails took %v, want bounded by timeout", elapsed)
	}
	if shipped != 0 {
		t.Fatalf("shipped = %d, want 0", shipped)
	}
	if want := []string{"first", "second"}; !slices.Equal(skipped, want) {
		t.Fatalf("skipped = %v, want %v", skipped, want)
	}
	if sh.called("second") {
		t.Fatal("Ship was called for second tenant after the deadline passed")
	}
}

func TestShipFinalTailsErrorDoesNotStopOthers(t *testing.T) {
	sh := &fakeTailShipper{behaviors: map[string]func(context.Context) (int, error){
		"first":  returnErr(errors.New("sink unavailable")),
		"second": returnN(3),
	}}
	targets := []shipTarget{{Tenant: "first"}, {Tenant: "second"}}

	shipped, skipped := shipFinalTails(sh, targets, time.Second, discardLogger(), nil)

	if shipped != 3 {
		t.Fatalf("shipped = %d, want 3", shipped)
	}
	if want := []string{"first"}; !slices.Equal(skipped, want) {
		t.Fatalf("skipped = %v, want %v", skipped, want)
	}
	if !sh.called("second") {
		t.Fatal("Ship was not called for second tenant after first failed")
	}
}
