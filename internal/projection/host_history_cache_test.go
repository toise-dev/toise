package projection

import (
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func TestHostNameClaimsCache(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "host-1", "shared", t0))
	g.Apply(hostEv(model.EntityCreated, "e2", "host-2", "shared", t0))

	first := g.HostNameClaims()
	second := g.HostNameClaims()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("cached claims differ: first %#v, second %#v", first, second)
	}
	if got := g.hosts.computes.Load(); got != 1 {
		t.Fatalf("computes after two reads = %d, want 1", got)
	}

	g.Apply(hostEv(model.EntityCreated, "e3", "host-3", "other", t0))
	g.HostNameClaims()
	if got := g.hosts.computes.Load(); got != 2 {
		t.Fatalf("computes after host write = %d, want 2", got)
	}

	g.Apply(hostEv(model.EntityCreated, "e4", "host-4", "shared", t0))
	claims := g.HostNameClaims()
	want := []string{"host-1", "host-2", "host-4"}
	if got := claims.Shared[model.HostNameKey("shared")]; !reflect.DeepEqual(got, want) {
		t.Fatalf("shared host ids = %v, want %v", got, want)
	}
	if got := g.hosts.computes.Load(); got != 3 {
		t.Fatalf("computes after second host write = %d, want 3", got)
	}
}

func TestHostNameClaimsCacheRestoreInvalidates(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "host-1", "shared", t0))
	g.HostNameClaims()
	before := g.hosts.computes.Load()

	other := New()
	other.Apply(hostEv(model.EntityCreated, "e2", "host-2", "other", t0))
	blob, err := other.HostHistoryBlob()
	if err != nil {
		t.Fatalf("HostHistoryBlob: %v", err)
	}
	if err := g.RestoreHostHistory(blob); err != nil {
		t.Fatalf("RestoreHostHistory: %v", err)
	}

	g.HostNameClaims()
	if got := g.hosts.computes.Load(); got != before+1 {
		t.Fatalf("computes after restore = %d, want %d", got, before+1)
	}
}
