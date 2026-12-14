package projection

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func hostEv(ct model.ChangeType, id, hid, name string, t time.Time) model.Event {
	return model.Event{
		Entity: &model.EntityEvent{
			ChangeType: ct,
			Entity: model.Entity{
				ID:       model.EntityID(id),
				Type:     model.TypeHost,
				Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(hid)}},
				Attributes: []model.KeyValue{
					{Key: "host.name", Value: model.StringValue(name)},
				},
			},
			EventTime:  t,
			RecordedAt: t,
		},
	}
}

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func TestHostReplacedIsReported(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	g.Apply(hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)))

	claims := g.HostNameClaims()
	if want := map[string][]string{"h-new": {"h-old"}}; !reflect.DeepEqual(claims.Replaced, want) {
		t.Fatalf("Replaced = %v, want %v", claims.Replaced, want)
	}
	if len(claims.Shared) != 0 {
		t.Fatalf("Shared = %v, want empty", claims.Shared)
	}
}

func TestTransientSecondHostIsNotAReplacement(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-1", "web01", t0))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-2", "web01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityDeleted, "e2", "h-2", "web01", t0.Add(2*time.Hour)))
	g.Apply(hostEv(model.EntityAttributeUpdated, "e1", "h-1", "web01", t0.Add(3*time.Hour)))

	claims := g.HostNameClaims()
	if len(claims.Replaced) != 0 {
		t.Fatalf("Replaced = %v, want empty", claims.Replaced)
	}
}

func TestTwoLiveHostsShareAName(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-a", "web01", t0))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-b", "web01.example.net", t0.Add(time.Hour)))

	claims := g.HostNameClaims()
	if want := map[string][]string{"web01": {"h-a", "h-b"}}; !reflect.DeepEqual(claims.Shared, want) {
		t.Fatalf("Shared = %v, want %v", claims.Shared, want)
	}
	if len(claims.Replaced) != 0 {
		t.Fatalf("Replaced = %v, want empty", claims.Replaced)
	}
}

func TestRenamedHostIsNoClaim(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-1", "DASH01", t0))
	g.Apply(hostEv(model.EntityAttributeUpdated, "e1", "h-1", "dash01.example.net", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityAttributeUpdated, "e1", "h-1", "report01", t0.Add(2*time.Hour)))

	claims := g.HostNameClaims()
	if len(claims.Shared) != 0 || len(claims.Replaced) != 0 {
		t.Fatalf("claims = %+v, want empty", claims)
	}
}

func TestReplacementLeavesTheWindow(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	g.Apply(hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e3", "h-z", "other01", t0.Add(31*24*time.Hour)))

	claims := g.HostNameClaims()
	if len(claims.Replaced) != 0 {
		t.Fatalf("Replaced = %v, want empty", claims.Replaced)
	}
}

func TestHostHistorySurvivesRestart(t *testing.T) {
	g1 := New()
	g1.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	g1.Apply(hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)))
	g1.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)))

	blob, err := g1.HostHistoryBlob()
	if err != nil {
		t.Fatalf("HostHistoryBlob: %v", err)
	}

	g2 := New()
	g2.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(5*time.Hour)))
	if err := g2.RestoreHostHistory(blob); err != nil {
		t.Fatalf("RestoreHostHistory: %v", err)
	}

	if !reflect.DeepEqual(g2.HostNameClaims(), g1.HostNameClaims()) {
		t.Fatalf("claims = %+v, want %+v", g2.HostNameClaims(), g1.HostNameClaims())
	}
}

func TestHostHistoryIsDeterministic(t *testing.T) {
	events := []model.Event{
		hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0),
		hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)),
		hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)),
	}

	g1, g2 := New(), New()
	for _, ev := range events {
		g1.Apply(ev)
		g2.Apply(ev)
	}

	if !reflect.DeepEqual(g1.HostNameClaims(), g2.HostNameClaims()) {
		t.Fatalf("claims differ: %+v vs %+v", g1.HostNameClaims(), g2.HostNameClaims())
	}
	b1, err := g1.HostHistoryBlob()
	if err != nil {
		t.Fatalf("HostHistoryBlob: %v", err)
	}
	b2, err := g2.HostHistoryBlob()
	if err != nil {
		t.Fatalf("HostHistoryBlob: %v", err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("blobs differ")
	}
}

func TestRestoreIgnoresEmptyBlob(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	before := g.HostNameClaims()

	if err := g.RestoreHostHistory(nil); err != nil {
		t.Fatalf("RestoreHostHistory(nil) = %v, want nil", err)
	}
	if !reflect.DeepEqual(g.HostNameClaims(), before) {
		t.Fatalf("claims changed after empty restore")
	}
}

func TestRestartKeepsFirstSeenOfTheOriginal(t *testing.T) {
	g1 := New()
	g1.Apply(hostEv(model.EntityCreated, "e1", "h-1", "web01", t0))
	g1.Apply(hostEv(model.EntityCreated, "e2", "h-2", "web01", t0.Add(time.Hour)))
	g1.Apply(hostEv(model.EntityDeleted, "e2", "h-2", "web01", t0.Add(2*time.Hour)))
	g1.Apply(hostEv(model.EntityAttributeUpdated, "e1", "h-1", "web01", t0.Add(3*time.Hour)))

	blob, err := g1.HostHistoryBlob()
	if err != nil {
		t.Fatalf("HostHistoryBlob: %v", err)
	}

	g2 := New()
	g2.Apply(hostEv(model.EntityCreated, "e1", "h-1", "web01", t0.Add(5*time.Hour)))
	if err := g2.RestoreHostHistory(blob); err != nil {
		t.Fatalf("RestoreHostHistory: %v", err)
	}

	if len(g2.HostNameClaims().Replaced) != 0 {
		t.Fatalf("Replaced = %v, want empty", g2.HostNameClaims().Replaced)
	}
}

func TestPruneDropsHostsDeletedBeforeTheWindow(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	g.Apply(hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e3", "h-z", "zz01", t0.Add(31*24*time.Hour)))

	if _, kept := g.hosts.byID["h-old"]; kept {
		t.Fatalf("h-old still in g.hosts.byID, want pruned")
	}
}

func TestTwoLiveHostsAndAnOlderDeletedOneAreNoReplacement(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e0", "h-0", "web01", t0))
	g.Apply(hostEv(model.EntityDeleted, "e0", "h-0", "web01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e1", "h-1", "web01", t0.Add(2*time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-2", "web01", t0.Add(3*time.Hour)))

	claims := g.HostNameClaims()
	if len(claims.Replaced) != 0 {
		t.Fatalf("Replaced = %v, want empty", claims.Replaced)
	}
	if want := []string{"h-1", "h-2"}; !reflect.DeepEqual(claims.Shared["web01"], want) {
		t.Fatalf("Shared[web01] = %v, want %v", claims.Shared["web01"], want)
	}
}

func TestResurrectedHostIsLiveAgain(t *testing.T) {
	g := New()
	g.Apply(hostEv(model.EntityCreated, "e1", "h-old", "mail01", t0))
	g.Apply(hostEv(model.EntityDeleted, "e1", "h-old", "mail01", t0.Add(time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(2*time.Hour)))
	g.Apply(hostEv(model.EntityDeleted, "e2", "h-new", "MAIL01.example.net", t0.Add(3*time.Hour)))
	g.Apply(hostEv(model.EntityCreated, "e2", "h-new", "MAIL01.example.net", t0.Add(4*time.Hour)))

	claims := g.HostNameClaims()
	if want := map[string][]string{"h-new": {"h-old"}}; !reflect.DeepEqual(claims.Replaced, want) {
		t.Fatalf("Replaced = %v, want %v", claims.Replaced, want)
	}
}
