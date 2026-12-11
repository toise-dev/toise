package projection

import (
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func mustApply(t *testing.T, g *Graph, ev model.Event) {
	t.Helper()
	g.Apply(ev)
}

func newGraphWith(t *testing.T, events ...model.Event) *Graph {
	t.Helper()
	g := New()
	for _, ev := range events {
		mustApply(t, g, ev)
	}
	return g
}

func assertIndexKeyAbsent(t *testing.T, index map[string]map[model.EntityID]struct{}, key, label string) {
	t.Helper()
	if _, ok := index[key]; ok {
		t.Fatalf("%s: internal index still contains key %q: %v", label, key, index[key])
	}
}

func listenerCreated(id model.EntityID, bind string) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		ChangeType: model.EntityCreated,
		Entity: model.Entity{
			ID:         id,
			Type:       model.TypeServiceListener,
			Identity:   []model.KeyValue{kv("service.endpoint", string(id)+":80/tcp")},
			Attributes: []model.KeyValue{kv("listen.address", bind)},
		},
	}}
}

func TestResolveIndexListenerBindFollowsAttributeUpdate(t *testing.T) {
	const id = model.EntityID("l1")
	g := newGraphWith(t, listenerCreated(id, "10.0.0.1"))

	if got := g.ListenersByBindAddress("10.0.0.1"); len(got) != 1 || got[0].ID != id {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) = %v, want exactly [%s] right after creation", got, id)
	}

	e, _ := g.stored(id)
	e.Attributes = []model.KeyValue{kv("listen.address", "10.0.0.2")}
	mustApply(t, g, model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: e}})

	if got := g.ListenersByBindAddress("10.0.0.1"); len(got) != 0 {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) = %v, want empty after attribute update", got)
	}
	assertIndexKeyAbsent(t, g.resolve.listenersByBind, "10.0.0.1", "listenersByBind after attribute update")

	got := g.ListenersByBindAddress("10.0.0.2")
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("ListenersByBindAddress(10.0.0.2) = %v, want exactly [%s]", got, id)
	}
	v, ok := riAttr(got[0], "listen.address")
	if !ok || v != "10.0.0.2" {
		t.Fatalf("listener attribute listen.address = %q (ok=%v), want 10.0.0.2", v, ok)
	}
}

func TestResolveIndexDeleteRemovesKey(t *testing.T) {
	hostID := model.EntityID("h1")
	addrID := model.EntityID("a1")
	epID := model.EntityID("e1")
	listID := model.EntityID("l1")

	g := newGraphWith(t,
		entityCreated(hostID, model.TypeHost, kv("host.id", "h1")),
		entityCreated(addrID, model.TypeNetworkAddress, kv("network.address", "10.0.0.1")),
		entityCreated(epID, model.TypeNetworkEndpoint, kv("server.address", "10.0.0.9"), kv("host.id", "h1")),
		listenerCreated(listID, "10.0.0.1"),
	)

	for _, id := range []model.EntityID{hostID, addrID, epID, listID} {
		mustApply(t, g, model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: mustStored(t, g, id)}})
	}

	if got := g.HostsByHostID("h1"); len(got) != 0 {
		t.Fatalf("HostsByHostID(h1) = %v, want empty", got)
	}
	assertIndexKeyAbsent(t, g.resolve.hostsByHostID, "h1", "hostsByHostID after delete")

	if got := g.AddressesByValue("10.0.0.1"); len(got) != 0 {
		t.Fatalf("AddressesByValue(10.0.0.1) = %v, want empty", got)
	}
	assertIndexKeyAbsent(t, g.resolve.addressesByValue, "10.0.0.1", "addressesByValue after delete")

	if got := g.EndpointsByAddress("10.0.0.9"); len(got) != 0 {
		t.Fatalf("EndpointsByAddress(10.0.0.9) = %v, want empty", got)
	}
	assertIndexKeyAbsent(t, g.resolve.endpointsByAddress, "10.0.0.9", "endpointsByAddress after delete")

	if got := g.EndpointsByHostID("h1"); len(got) != 0 {
		t.Fatalf("EndpointsByHostID(h1) = %v, want empty", got)
	}
	assertIndexKeyAbsent(t, g.resolve.endpointsByHostID, "h1", "endpointsByHostID after delete")

	if got := g.ListenersByBindAddress("10.0.0.1"); len(got) != 0 {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) = %v, want empty", got)
	}
	assertIndexKeyAbsent(t, g.resolve.listenersByBind, "10.0.0.1", "listenersByBind after delete")
}

func TestResolveIndexResurrection(t *testing.T) {
	const id = model.EntityID("l1")
	g := newGraphWith(t, listenerCreated(id, "10.0.0.1"))

	mustApply(t, g, model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: mustStored(t, g, id)}})
	assertIndexKeyAbsent(t, g.resolve.listenersByBind, "10.0.0.1", "listenersByBind after delete")

	mustApply(t, g, listenerCreated(id, "10.0.0.1"))

	got := g.ListenersByBindAddress("10.0.0.1")
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) = %v, want exactly [%s] after re-create", got, id)
	}
	ids := g.resolve.listenersByBind["10.0.0.1"]
	if len(ids) != 1 {
		t.Fatalf("internal listenersByBind[10.0.0.1] = %v, want exactly one entry after re-create", ids)
	}
	if _, ok := ids[id]; !ok {
		t.Fatalf("internal listenersByBind[10.0.0.1] missing id %s after re-create", id)
	}
}

func TestResolveIndexIdentityChange(t *testing.T) {
	const id = model.EntityID("e1")
	g := newGraphWith(t, entityCreated(id, model.TypeNetworkEndpoint, kv("server.address", "10.0.0.9")))

	e, _ := g.stored(id)
	e.Identity = []model.KeyValue{kv("server.address", "10.0.0.8")}
	mustApply(t, g, model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityIdentityChanged, Entity: e}})

	if got := g.EndpointsByAddress("10.0.0.9"); len(got) != 0 {
		t.Fatalf("EndpointsByAddress(10.0.0.9) = %v, want empty after identity change", got)
	}
	assertIndexKeyAbsent(t, g.resolve.endpointsByAddress, "10.0.0.9", "endpointsByAddress after identity change")

	got := g.EndpointsByAddress("10.0.0.8")
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("EndpointsByAddress(10.0.0.8) = %v, want exactly [%s]", got, id)
	}
}

func TestResolveIndexOrderAndTypes(t *testing.T) {
	g := newGraphWith(t,
		listenerCreated(model.EntityID("b"), "10.0.0.1"),
		listenerCreated(model.EntityID("a"), "10.0.0.1"),
		entityCreated(model.EntityID("s1"), model.TypeHostService, kv("host.id", "h1")),
		listenerCreated(model.EntityID("l2"), ""),
	)

	got := g.ListenersByBindAddress("10.0.0.1")
	if len(got) != 2 {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) returned %d entities, want 2", len(got))
	}
	if got[0].ID != model.EntityID("a") || got[1].ID != model.EntityID("b") {
		t.Fatalf("ListenersByBindAddress(10.0.0.1) order = [%s, %s], want [a, b]", got[0].ID, got[1].ID)
	}

	if got := g.HostsByHostID("h1"); len(got) != 0 {
		t.Fatalf("HostsByHostID(h1) = %v, want empty; host.service entities must not be indexed as hosts", got)
	}

	for name, index := range map[string]map[string]map[model.EntityID]struct{}{
		"hostsByHostID":      g.resolve.hostsByHostID,
		"listenersByBind":    g.resolve.listenersByBind,
		"addressesByValue":   g.resolve.addressesByValue,
		"endpointsByAddress": g.resolve.endpointsByAddress,
		"endpointsByHostID":  g.resolve.endpointsByHostID,
	} {
		if _, ok := index[""]; ok {
			t.Fatalf("%s contains empty-string key %v; empty values must not be indexed", name, index[""])
		}
	}
}

func mustStored(t *testing.T, g *Graph, id model.EntityID) model.Entity {
	t.Helper()
	e, ok := g.stored(id)
	if !ok {
		t.Fatalf("entity %q not stored", id)
	}
	return e
}
