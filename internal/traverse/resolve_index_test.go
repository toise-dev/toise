package traverse_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/traverse"
)

// scanOnly exposes only the full-scan Graph surface, so it exercises the
// reference path even though the wrapped graph has the index methods.
type scanOnly struct {
	g *projection.Graph
}

func (s scanOnly) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	return s.g.GetEntity(id)
}

func (s scanOnly) ListEntities(typ string) []model.Entity {
	return s.g.ListEntities(typ)
}

func (s scanOnly) ListRelations(typ string, from, to model.EntityID) []model.Relation {
	return s.g.ListRelations(typ, from, to)
}

func (s scanOnly) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	return s.g.RelationsTouching(id, relType)
}

var _ traverse.Graph = scanOnly{}

// noScan forbids the full-scan methods, proving the indexed path never falls
// back to them.
type noScan struct {
	g *projection.Graph
	t *testing.T
}

func (s noScan) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	return s.g.GetEntity(id)
}

func (s noScan) ListEntities(string) []model.Entity {
	s.t.Fatalf("full scan: ListEntities called on indexed path")
	return nil
}

func (s noScan) ListRelations(string, model.EntityID, model.EntityID) []model.Relation {
	s.t.Fatalf("full scan: ListRelations called on indexed path")
	return nil
}

func (s noScan) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	return s.g.RelationsTouching(id, relType)
}

func (s noScan) HostsByHostID(hostID string) []model.Entity {
	return s.g.HostsByHostID(hostID)
}

func (s noScan) ListenersByBindAddress(addr string) []model.Entity {
	return s.g.ListenersByBindAddress(addr)
}

func (s noScan) AddressesByValue(addr string) []model.Entity {
	return s.g.AddressesByValue(addr)
}

func (s noScan) EndpointsByAddress(addr string) []model.Entity {
	return s.g.EndpointsByAddress(addr)
}

func (s noScan) EndpointsByHostID(hostID string) []model.Entity {
	return s.g.EndpointsByHostID(hostID)
}

var (
	_ traverse.Graph        = noScan{}
	_ traverse.ResolveIndex = noScan{}
)

// countingIndex is noScan plus counters, to assert cost independence.
type countingIndex struct {
	g             *projection.Graph
	t             *testing.T
	indexCalls    int
	touchingCalls int
}

func (c *countingIndex) GetEntity(id model.EntityID) (model.Entity, bool, bool) {
	return c.g.GetEntity(id)
}

func (c *countingIndex) ListEntities(string) []model.Entity {
	c.t.Fatalf("full scan: ListEntities called on indexed path")
	return nil
}

func (c *countingIndex) ListRelations(string, model.EntityID, model.EntityID) []model.Relation {
	c.t.Fatalf("full scan: ListRelations called on indexed path")
	return nil
}

func (c *countingIndex) RelationsTouching(id model.EntityID, relType string) []model.Relation {
	c.touchingCalls++
	return c.g.RelationsTouching(id, relType)
}

func (c *countingIndex) HostsByHostID(hostID string) []model.Entity {
	c.indexCalls++
	return c.g.HostsByHostID(hostID)
}

func (c *countingIndex) ListenersByBindAddress(addr string) []model.Entity {
	c.indexCalls++
	return c.g.ListenersByBindAddress(addr)
}

func (c *countingIndex) AddressesByValue(addr string) []model.Entity {
	c.indexCalls++
	return c.g.AddressesByValue(addr)
}

func (c *countingIndex) EndpointsByAddress(addr string) []model.Entity {
	c.indexCalls++
	return c.g.EndpointsByAddress(addr)
}

func (c *countingIndex) EndpointsByHostID(hostID string) []model.Entity {
	c.indexCalls++
	return c.g.EndpointsByHostID(hostID)
}

func hostAddress(i int) string {
	return fmt.Sprintf("10.%d.%d.1", i/256, i%256+1)
}

// buildFleet seeds a deterministic pseudo-random fleet of the given host count
// with a per-host shape identical across fleet sizes, plus the edge cases the
// resolution paths must agree on.
func buildFleet(t *testing.T, hosts int) *projection.Graph {
	t.Helper()
	r := rand.New(rand.NewPCG(42, 42))
	g := projection.New()
	created := func(typ string, identity, attrs []model.KeyValue) model.Entity {
		e := model.Entity{ID: model.NewEntityID(), Type: typ, Identity: identity, Attributes: attrs}
		g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: e}})
		return e
	}
	rel := func(typ string, from, to model.EntityID) {
		g.Apply(model.Event{Relation: &model.RelationEvent{ChangeType: model.RelationAdded, Relation: model.NewRelation(typ, from, to)}})
	}
	kv := func(k, v string) model.KeyValue {
		return model.KeyValue{Key: k, Value: model.StringValue(v)}
	}

	for i := 0; i < hosts; i++ {
		hostID := fmt.Sprintf("h%d", i)
		addr := hostAddress(i)
		host := created(model.TypeHost, []model.KeyValue{kv("host.id", hostID)}, nil)
		iface := created(model.TypeNetworkInterface, nil, nil)
		rel(model.RelHasInterface, host.ID, iface.ID)
		ad := created(model.TypeNetworkAddress, []model.KeyValue{kv("network.address", addr)}, nil)
		rel(model.RelBoundTo, ad.ID, iface.ID)

		port := fmt.Sprintf("%d", 8000+r.IntN(1000))
		proto := "tcp"
		if r.IntN(2) == 0 {
			proto = "udp"
		}
		bind := addr
		switch r.IntN(3) {
		case 0:
			bind = "0.0.0.0"
		case 1:
			bind = ""
		}
		if i == 0 {
			bind = addr // so the duplicate-bind tie-break below is on a real address
		}
		mkListener := func() model.Entity {
			return created(model.TypeServiceListener,
				[]model.KeyValue{kv("service.endpoint", fmt.Sprintf("h%d:%s/%s", i, port, proto))},
				[]model.KeyValue{kv("listen.address", bind)})
		}
		l := mkListener()
		rel(model.RelRunsOn, l.ID, host.ID)
		if i == 0 {
			// Two listeners on the same address and port: the smallest id wins.
			l2 := mkListener()
			rel(model.RelRunsOn, l2.ID, host.ID)
		}
		if i == 1 {
			updated := l
			updated.Attributes = []model.KeyValue{kv("listen.address", addr)}
			g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityAttributeUpdated, Entity: updated}})
		}
		if i == 2 {
			// Deleted, then resurrected with the same id.
			g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: l}})
			g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityCreated, Entity: l}})
		}
		if i == 3 {
			g.Apply(model.Event{Entity: &model.EntityEvent{ChangeType: model.EntityDeleted, Entity: ad}})
		}

		mkEp := func(a, p, tr, hid string) model.Entity {
			identity := []model.KeyValue{kv("server.address", a)}
			if p != "" {
				identity = append(identity, kv("server.port", p))
			}
			if tr != "" {
				identity = append(identity, kv("network.transport", tr))
			}
			if hid != "" {
				identity = append(identity, kv("host.id", hid))
			}
			return created(model.TypeNetworkEndpoint, identity, nil)
		}
		first := mkEp(addr, port, proto, "") // always addresses this host's listener
		if i%3 == 0 {
			mkEp("127.0.0.1", port, proto, hostID) // host-scoped
		}
		if i%5 == 0 {
			mkEp("192.0.2.9", port, proto, "") // unknown, off-fleet address
		}
		if i%7 == 0 {
			mkEp(addr, "", proto, "") // empty port resolves to the host
		}
		if i%4 == 1 {
			// A listener bound to an address no network.address models: only the
			// endpoint-addressing-the-bind-address candidate path can find it.
			ghost := fmt.Sprintf("172.16.%d.1", i)
			gl := created(model.TypeServiceListener,
				[]model.KeyValue{kv("service.endpoint", fmt.Sprintf("h%d:9443/tcp", i))},
				[]model.KeyValue{kv("listen.address", ghost)})
			rel(model.RelRunsOn, gl.ID, host.ID)
			gEp := mkEp(ghost, "9443", "tcp", "")
			gInst := created(model.TypeServiceInstance, nil, nil)
			rel(model.RelDependsOn, gInst.ID, gEp.ID)
		}
		// One dependent per host so impact has depends_on edges to follow.
		inst := created(model.TypeServiceInstance, nil, nil)
		rel(model.RelDependsOn, inst.ID, first.ID)
	}
	return g
}

func TestIndexedResolutionMatchesScan(t *testing.T) {
	g := buildFleet(t, 40)
	scan := scanOnly{g: g}
	indexed := noScan{g: g, t: t}

	endpoints := g.ListEntities(model.TypeNetworkEndpoint)
	if len(endpoints) == 0 {
		t.Fatal("no endpoints generated")
	}
	for _, ep := range endpoints {
		want, wantOK := traverse.ResolveEndpoint(scan, ep)
		got, gotOK := traverse.ResolveEndpoint(indexed, ep)
		if wantOK != gotOK {
			t.Fatalf("endpoint %s: ok mismatch: scan=%v indexed=%v", ep.ID, wantOK, gotOK)
		}
		if wantOK && want.ID != got.ID {
			t.Fatalf("endpoint %s: resolved %s via scan but %s via index", ep.ID, want.ID, got.ID)
		}
	}
}

func TestIndexedImpactMatchesScan(t *testing.T) {
	g := buildFleet(t, 40)
	scan := scanOnly{g: g}
	indexed := noScan{g: g, t: t}

	var seeds []model.EntityID
	for _, typ := range []string{model.TypeServiceListener, model.TypeHost} {
		for _, e := range g.ListEntities(typ) {
			seeds = append(seeds, e.ID)
		}
	}
	for _, seed := range seeds {
		want, wantByType := traverse.Impact(scan, []model.EntityID{seed}, 3)
		got, gotByType := traverse.Impact(indexed, []model.EntityID{seed}, 3)
		if len(want) != len(got) {
			t.Fatalf("seed %s: impacted count mismatch: scan=%d indexed=%d", seed, len(want), len(got))
		}
		for i := range want {
			if want[i].Entity.ID != got[i].Entity.ID ||
				want[i].Depth != got[i].Depth ||
				want[i].Via != got[i].Via {
				t.Fatalf("seed %s: impacted[%d] mismatch: scan=(%s,%d,%s) indexed=(%s,%d,%s)",
					seed, i, want[i].Entity.ID, want[i].Depth, want[i].Via,
					got[i].Entity.ID, got[i].Depth, got[i].Via)
			}
		}
		if len(wantByType) != len(gotByType) {
			t.Fatalf("seed %s: byType mismatch: scan=%v indexed=%v", seed, wantByType, gotByType)
		}
		for typ, n := range wantByType {
			if gotByType[typ] != n {
				t.Fatalf("seed %s: byType[%s] mismatch: scan=%d indexed=%d", seed, typ, n, gotByType[typ])
			}
		}
	}
}

func TestResolveCostIndependentOfFleetSize(t *testing.T) {
	counts := func(hosts int) (indexCalls, touchingCalls int) {
		g := buildFleet(t, hosts)
		c := &countingIndex{g: g, t: t}

		// The endpoint addressing host 4's only listener: host 0 carries the
		// duplicate-bind tie, which the bind and host-port lookups break differently.
		var ep model.Entity
		for _, e := range g.ListEntities(model.TypeNetworkEndpoint) {
			if traverseAttr(e, "server.address") == hostAddress(4) && traverseAttr(e, "host.id") == "" && traverseAttr(e, "server.port") != "" {
				ep = e
				break
			}
		}
		if ep.ID == "" {
			t.Fatalf("fleets of %d hosts: no endpoint pointing at host 4", hosts)
		}
		res, ok := traverse.ResolveEndpoint(c, ep)
		if !ok {
			t.Fatalf("fleets of %d hosts: endpoint did not resolve", hosts)
		}

		// The listener the endpoint resolves to, not the first runs_on edge:
		// host 0 has two listeners and relation ids are random per run.
		listener := res.ID
		traverse.Impact(c, []model.EntityID{listener}, 2)
		return c.indexCalls, c.touchingCalls
	}

	smallIdx, smallTouch := counts(50)
	largeIdx, largeTouch := counts(2000)
	if smallIdx != largeIdx || smallTouch != largeTouch {
		t.Fatalf("cost depends on fleet size: small=(index %d, touching %d) large=(index %d, touching %d)",
			smallIdx, smallTouch, largeIdx, largeTouch)
	}
}

func traverseAttr(e model.Entity, key string) string {
	for _, kv := range e.Identity {
		if kv.Key == key {
			return kv.Value.Display()
		}
	}
	return ""
}
