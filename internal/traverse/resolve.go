package traverse

import (
	"strings"

	"github.com/toise-dev/toise/internal/model"
)

// ResolveIndex is an optional index a Graph can offer so that endpoint
// resolution touches only the entities that can possibly answer a lookup,
// instead of scanning and sorting the whole graph. A projection.Graph
// implements it; a Graph that does not keeps the scan path. All methods
// return only live entities, sorted by EntityID ascending.
type ResolveIndex interface {
	HostsByHostID(hostID string) []model.Entity
	ListenersByBindAddress(addr string) []model.Entity
	AddressesByValue(addr string) []model.Entity
	EndpointsByAddress(addr string) []model.Entity
	EndpointsByHostID(hostID string) []model.Entity
}

// ResolveEndpoint binds an observed network.endpoint entity (identity
// {server.address, server.port, network.transport}) to the canonical entity it
// denotes: the remote service.listener, or its host when no specific listener
// is known. It is a READ-TIME overlay over already-registered topology and is
// NEVER written back into the log (#184) — the engine keeps only the
// producer-asserted fact "A depends_on <endpoint>", and this resolution is a
// derived projection (the ADR 0020 weighted-multi-source posture).
//
// Resolution tries, in order:
//  1. a service.listener that binds this address:port directly (listen.address);
//  2. the host that owns the address via the interface model
//     (network.address bound_to network.interface, host has_interface), then
//     that host's listener on the port — this covers wildcard (0.0.0.0) binds.
//
// A host-scoped endpoint (a fourth identity key `host.id`, the ADR 0032
// addendum form for host-local / link-local addresses) never enters that
// fleet-wide search: its address is only meaningful on the host that observed
// it, so resolution is confined to that host's listeners — a fleet-wide bind
// scan would re-merge at read time exactly what the fourth key made distinct.
//
// Returns the resolved entity and true; (zero, false) when the endpoint denotes
// nothing known (an external / off-fleet peer), which is itself a useful signal.
func ResolveEndpoint(g Graph, endpoint model.Entity) (model.Entity, bool) {
	addr := identityValue(endpoint, "server.address")
	if addr == "" {
		return model.Entity{}, false
	}
	port := identityValue(endpoint, "server.port")
	transport := identityValue(endpoint, "network.transport")

	if ix, ok := g.(ResolveIndex); ok {
		return resolveIndexed(ix, g, endpoint, addr, port, transport)
	}

	if hostID := identityValue(endpoint, "host.id"); hostID != "" {
		host, ok := hostByID(g, hostID)
		if !ok {
			return model.Entity{}, false
		}
		if port != "" {
			if l, ok := listenerOnHostPort(g, host, port, transport); ok {
				return l, true
			}
		}
		return host, true
	}

	if l, ok := listenerByBind(g, addr, port, transport); ok {
		return l, true
	}
	host, ok := hostForAddress(g, addr)
	if !ok {
		return model.Entity{}, false
	}
	if port != "" {
		if l, ok := listenerOnHostPort(g, host, port, transport); ok {
			return l, true
		}
	}
	return host, true
}

// resolveIndexed is the ResolveEndpoint decision tree over a ResolveIndex.
// The lookups and their ordering reproduce the scan path exactly: every index
// method returns candidates in EntityID order, which is the order ListEntities
// would have yielded.
func resolveIndexed(ix ResolveIndex, g Graph, endpoint model.Entity, addr, port, transport string) (model.Entity, bool) {
	if hostID := identityValue(endpoint, "host.id"); hostID != "" {
		hosts := ix.HostsByHostID(hostID)
		if len(hosts) == 0 {
			return model.Entity{}, false
		}
		host := hosts[0]
		if port != "" {
			if l, ok := listenerOnHostPort(g, host, port, transport); ok {
				return l, true
			}
		}
		return host, true
	}

	for _, l := range ix.ListenersByBindAddress(addr) {
		if port != "" && listenerPort(l) != port {
			continue
		}
		if protoMismatch(l, transport) {
			continue
		}
		return l, true
	}
	host, ok := hostForAddressIndexed(ix, g, addr)
	if !ok {
		return model.Entity{}, false
	}
	if port != "" {
		if l, ok := listenerOnHostPort(g, host, port, transport); ok {
			return l, true
		}
	}
	return host, true
}

// identityValue returns the value of an identifying attribute, or "".
func identityValue(e model.Entity, key string) string {
	for _, kv := range e.Identity {
		if kv.Key == key {
			return kv.Value.Display()
		}
	}
	return ""
}

// attrValue returns the value of a descriptive attribute, or "".
func attrValue(e model.Entity, key string) string {
	for _, kv := range e.Attributes {
		if kv.Key == key {
			return kv.Value.Display()
		}
	}
	return ""
}

// listenerPort extracts the port from a service.listener's service.endpoint
// identity, formatted "<host>:<port>[/<proto>]". Parsing relies only on the port
// being the last ':'-delimited segment before an optional trailing "/<proto>";
// the host prefix is opaque (a host id or name, and may itself contain colons).
func listenerPort(l model.Entity) string {
	ep := identityValue(l, "service.endpoint")
	if slash := strings.LastIndex(ep, "/"); slash >= 0 {
		ep = ep[:slash]
	}
	colon := strings.LastIndex(ep, ":")
	if colon < 0 {
		return ""
	}
	return ep[colon+1:]
}

// listenerProto extracts the transport from a service.listener's service.endpoint
// ("<host>:<port>/<proto>"), or "" when the listener does not encode one.
func listenerProto(l model.Entity) string {
	ep := identityValue(l, "service.endpoint")
	if slash := strings.LastIndex(ep, "/"); slash >= 0 {
		return ep[slash+1:]
	}
	return ""
}

// protoMismatch reports whether a listener's transport is known to differ from
// the endpoint's. Both must be known to count: a listener that encodes no proto
// stays a candidate rather than being wrongly excluded. This keeps a tcp endpoint
// from resolving to a udp listener on the same host:port (they are distinct
// entities — network.transport is part of the endpoint identity).
func protoMismatch(l model.Entity, transport string) bool {
	p := listenerProto(l)
	return p != "" && transport != "" && p != transport
}

// listenerByBind finds a listener that binds addr (a concrete, non-wildcard IP)
// on port and transport. Works without the interface model, for listeners that
// bind a specific address. This is the full-scan reference path.
func listenerByBind(g Graph, addr, port, transport string) (model.Entity, bool) {
	for _, l := range g.ListEntities(model.TypeServiceListener) {
		if attrValue(l, "listen.address") != addr {
			continue
		}
		if port != "" && listenerPort(l) != port {
			continue
		}
		if protoMismatch(l, transport) {
			continue
		}
		return l, true
	}
	return model.Entity{}, false
}

// hostByID finds the live host whose identity host.id equals id. This is the
// full-scan reference path.
func hostByID(g Graph, id string) (model.Entity, bool) {
	for _, h := range g.ListEntities(model.TypeHost) {
		if identityValue(h, "host.id") == id {
			return h, true
		}
	}
	return model.Entity{}, false
}

// hostForAddress resolves an IP to the host that owns it via the interface
// model: network.address(addr) bound_to network.interface, host has_interface.
// This is the full-scan reference path for the address lookup; the interface
// walk itself uses RelationsTouching, which both paths share.
func hostForAddress(g Graph, addr string) (model.Entity, bool) {
	var addrID model.EntityID
	found := false
	for _, a := range g.ListEntities(model.TypeNetworkAddress) {
		if identityValue(a, "network.address") == addr {
			addrID = a.ID
			found = true
			break
		}
	}
	if !found {
		return model.Entity{}, false
	}
	return hostViaInterfaces(g, addrID)
}

// hostForAddressIndexed is hostForAddress over a ResolveIndex: the first
// address (in EntityID order, as the scan would find it) followed through the
// interface walk.
func hostForAddressIndexed(ix ResolveIndex, g Graph, addr string) (model.Entity, bool) {
	addrs := ix.AddressesByValue(addr)
	if len(addrs) == 0 {
		return model.Entity{}, false
	}
	return hostViaInterfaces(g, addrs[0].ID)
}

// hostViaInterfaces walks address -> bound_to -> interface <- has_interface ->
// host. RelationsTouching returns relations sorted by relation id, matching
// the ListRelations calls it replaces.
func hostViaInterfaces(g Graph, addrID model.EntityID) (model.Entity, bool) {
	for _, bt := range g.RelationsTouching(addrID, model.RelBoundTo) {
		if bt.From != addrID {
			continue
		}
		for _, hi := range g.RelationsTouching(bt.To, model.RelHasInterface) {
			if hi.To != bt.To {
				continue
			}
			if h, ok, deleted := g.GetEntity(hi.From); ok && !deleted && h.Type == model.TypeHost {
				return h, true
			}
		}
	}
	return model.Entity{}, false
}

// listenerOnHostPort finds the service.listener on the given host bound to port,
// following the runs_on edges into the host. RelationsTouching(host.ID,
// RelRunsOn) with r.To == host.ID is equivalent to the ListRelations(RelRunsOn,
// "", host.ID) it replaces, in the same relation-id order.
func listenerOnHostPort(g Graph, host model.Entity, port, transport string) (model.Entity, bool) {
	for _, r := range g.RelationsTouching(host.ID, model.RelRunsOn) {
		if r.To != host.ID {
			continue
		}
		l, ok, deleted := g.GetEntity(r.From)
		if !ok || deleted || l.Type != model.TypeServiceListener {
			continue
		}
		if listenerPort(l) == port && !protoMismatch(l, transport) {
			return l, true
		}
	}
	return model.Entity{}, false
}
