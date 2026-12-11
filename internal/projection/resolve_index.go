package projection

import (
	"sort"

	"github.com/toise-dev/toise/internal/model"
)

type resolveIndex struct {
	hostsByHostID      map[string]map[model.EntityID]struct{}
	listenersByBind    map[string]map[model.EntityID]struct{}
	addressesByValue   map[string]map[model.EntityID]struct{}
	endpointsByAddress map[string]map[model.EntityID]struct{}
	endpointsByHostID  map[string]map[model.EntityID]struct{}
}

func newResolveIndex() resolveIndex {
	return resolveIndex{
		hostsByHostID:      make(map[string]map[model.EntityID]struct{}),
		listenersByBind:    make(map[string]map[model.EntityID]struct{}),
		addressesByValue:   make(map[string]map[model.EntityID]struct{}),
		endpointsByAddress: make(map[string]map[model.EntityID]struct{}),
		endpointsByHostID:  make(map[string]map[model.EntityID]struct{}),
	}
}

func riIdentity(e model.Entity, key string) (string, bool) {
	for _, kv := range e.Identity {
		if kv.Key == key {
			return kv.Value.Display(), true
		}
	}
	return "", false
}

func riAttr(e model.Entity, key string) (string, bool) {
	for _, kv := range e.Attributes {
		if kv.Key == key {
			return kv.Value.Display(), true
		}
	}
	return "", false
}

func (ix *resolveIndex) add(e model.Entity) {
	switch e.Type {
	case model.TypeHost:
		riIndexAdd(ix.hostsByHostID, e, "host.id", riIdentity)
	case model.TypeServiceListener:
		riIndexAdd(ix.listenersByBind, e, "listen.address", riAttr)
	case model.TypeNetworkAddress:
		riIndexAdd(ix.addressesByValue, e, "network.address", riIdentity)
	case model.TypeNetworkEndpoint:
		riIndexAdd(ix.endpointsByAddress, e, "server.address", riIdentity)
		riIndexAdd(ix.endpointsByHostID, e, "host.id", riIdentity)
	}
}

func (ix *resolveIndex) remove(e model.Entity) {
	switch e.Type {
	case model.TypeHost:
		riIndexRemove(ix.hostsByHostID, e, "host.id", riIdentity)
	case model.TypeServiceListener:
		riIndexRemove(ix.listenersByBind, e, "listen.address", riAttr)
	case model.TypeNetworkAddress:
		riIndexRemove(ix.addressesByValue, e, "network.address", riIdentity)
	case model.TypeNetworkEndpoint:
		riIndexRemove(ix.endpointsByAddress, e, "server.address", riIdentity)
		riIndexRemove(ix.endpointsByHostID, e, "host.id", riIdentity)
	}
}

func riIndexAdd(index map[string]map[model.EntityID]struct{}, e model.Entity, key string, lookup func(model.Entity, string) (string, bool)) {
	value, ok := lookup(e, key)
	if !ok || value == "" {
		return
	}
	ids, ok := index[value]
	if !ok {
		ids = make(map[model.EntityID]struct{})
		index[value] = ids
	}
	ids[e.ID] = struct{}{}
}

func riIndexRemove(index map[string]map[model.EntityID]struct{}, e model.Entity, key string, lookup func(model.Entity, string) (string, bool)) {
	value, ok := lookup(e, key)
	if !ok || value == "" {
		return
	}
	ids, ok := index[value]
	if !ok {
		return
	}
	delete(ids, e.ID)
	if len(ids) == 0 {
		delete(index, value)
	}
}

func (g *Graph) collectIndex(ids map[model.EntityID]struct{}) []model.Entity {
	result := make([]model.Entity, 0, len(ids))
	for id := range ids {
		entity, ok := g.entities[id]
		if !ok || g.deleted[id] {
			continue
		}
		result = append(result, entity)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ID < result[j].ID
	})
	return result
}

func (g *Graph) HostsByHostID(hostID string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.collectIndex(g.resolve.hostsByHostID[hostID])
}

func (g *Graph) ListenersByBindAddress(addr string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.collectIndex(g.resolve.listenersByBind[addr])
}

func (g *Graph) AddressesByValue(addr string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.collectIndex(g.resolve.addressesByValue[addr])
}

func (g *Graph) EndpointsByAddress(addr string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.collectIndex(g.resolve.endpointsByAddress[addr])
}

func (g *Graph) EndpointsByHostID(hostID string) []model.Entity {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.collectIndex(g.resolve.endpointsByHostID[hostID])
}
