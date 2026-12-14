package projection

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// hostHistoryWindow is how far back, in event time, the host history reaches.
const hostHistoryWindow = 30 * 24 * time.Hour

// hostRecord tracks one host.id over the history window.
type hostRecord struct {
	Key     string    `json:"k"`           // model.HostNameKey of the last host.name seen
	First   time.Time `json:"f"`           // earliest event time seen for this host.id
	Last    time.Time `json:"l"`           // latest event time seen
	Deleted time.Time `json:"d,omitempty"` // event time of the delete, zero while live
}

// hostHistory is a deterministic, replayable history of host entities.
type hostHistory struct {
	byID      map[string]*hostRecord // host.id -> record
	newest    time.Time              // latest event time observed, the window's anchor
	lastPrune time.Time              // newest at the time of the last pruning pass
}

// newHostHistory returns an empty host history.
func newHostHistory() hostHistory {
	return hostHistory{byID: map[string]*hostRecord{}}
}

// observe records one entity event into the history.
func (h *hostHistory) observe(ee *model.EntityEvent) {
	if ee == nil || ee.Entity.Type != model.TypeHost {
		return
	}
	id := ""
	for _, kv := range ee.Entity.Identity {
		if kv.Key == "host.id" && kv.Value.Str() != "" {
			id = kv.Value.Str()
			break
		}
	}
	if id == "" {
		return
	}
	t := ee.EventTime
	if t.After(h.newest) {
		h.newest = t
	}
	if ee.ChangeType == model.EntityDeleted {
		if r, ok := h.byID[id]; ok {
			r.Deleted = t
			if t.After(r.Last) {
				r.Last = t
			}
		}
	} else {
		r, ok := h.byID[id]
		if !ok {
			r = &hostRecord{First: t, Last: t}
			h.byID[id] = r
		} else {
			if t.Before(r.First) {
				r.First = t
			}
			if t.After(r.Last) {
				r.Last = t
			}
			if !r.Deleted.IsZero() && t.After(r.Deleted) {
				r.Deleted = time.Time{}
			}
		}
		for _, kv := range ee.Entity.Attributes {
			if kv.Key == "host.name" {
				if key := model.HostNameKey(kv.Value.Str()); key != "" {
					r.Key = key
				}
				break
			}
		}
	}
	if h.newest.Sub(h.lastPrune) >= time.Hour {
		h.prune()
	}
}

// prune drops deleted records older than the history window.
func (h *hostHistory) prune() {
	h.lastPrune = h.newest
	cutoff := h.newest.Add(-hostHistoryWindow)
	for id, r := range h.byID {
		if !r.Deleted.IsZero() && r.Deleted.Before(cutoff) {
			delete(h.byID, id)
		}
	}
}

// HostNameClaims is what the history says about host names right now.
type HostNameClaims struct {
	Shared   map[string][]string // name key -> host.id values of two or more LIVE hosts, sorted
	Replaced map[string][]string // host.id of a live host -> host.id values it replaced, sorted
}

// claims computes the current host name claims from the history.
func (h *hostHistory) claims() HostNameClaims {
	cutoff := h.newest.Add(-hostHistoryWindow)
	live := map[string][]string{} // key -> live host ids
	var deleted []*deletedHost    // records of deleted-in-window hosts
	for id, r := range h.byID {
		if r.Key == "" {
			continue
		}
		if r.Deleted.IsZero() {
			live[r.Key] = append(live[r.Key], id)
		} else if !r.Deleted.Before(cutoff) {
			deleted = append(deleted, &deletedHost{id: id, key: r.Key, first: r.First})
		}
	}
	c := HostNameClaims{
		Shared:   map[string][]string{},
		Replaced: map[string][]string{},
	}
	for key, ids := range live {
		slices.Sort(ids)
		if len(ids) > 1 {
			c.Shared[key] = ids
		}
	}
	for _, d := range deleted {
		ids := live[d.key]
		if len(ids) != 1 {
			continue
		}
		liveID := ids[0]
		if lr := h.byID[liveID]; lr != nil && d.first.Before(lr.First) {
			c.Replaced[liveID] = append(c.Replaced[liveID], d.id)
		}
	}
	for id, ids := range c.Replaced {
		slices.Sort(ids)
		c.Replaced[id] = ids
	}
	return c
}

// deletedHost pairs a host deleted within the window with its id.
type deletedHost struct {
	id    string
	key   string
	first time.Time
}

// HostNameClaims returns the claims under the read lock.
func (g *Graph) HostNameClaims() HostNameClaims {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.hosts.claims()
}

// hostHistoryBlob is the JSON form of the history used by snapshots.
type hostHistoryBlob struct {
	Records map[string]*hostRecord `json:"r"`
	Newest  time.Time              `json:"n"`
}

// HostHistoryBlob serializes the history as JSON for the snapshot, under the read lock.
func (g *Graph) HostHistoryBlob() ([]byte, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return json.Marshal(hostHistoryBlob{Records: g.hosts.byID, Newest: g.hosts.newest})
}

// RestoreHostHistory merges a snapshot blob into the history, under the write lock.
func (g *Graph) RestoreHostHistory(blob []byte) error {
	if len(blob) == 0 {
		return nil
	}
	var b hostHistoryBlob
	if err := json.Unmarshal(blob, &b); err != nil {
		return fmt.Errorf("restore host history: %w", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if b.Records == nil {
		b.Records = map[string]*hostRecord{}
	}
	if g.hosts.byID == nil {
		g.hosts.byID = map[string]*hostRecord{}
	}
	merged := make(map[string]*hostRecord, len(g.hosts.byID)+len(b.Records))
	for id, r := range b.Records {
		merged[id] = r
	}
	for id, r := range g.hosts.byID {
		if old, ok := merged[id]; ok {
			m := *r
			if old.First.Before(m.First) {
				m.First = old.First
			}
			merged[id] = &m
		} else {
			merged[id] = r
		}
	}
	g.hosts.byID = merged
	if b.Newest.After(g.hosts.newest) {
		g.hosts.newest = b.Newest
	}
	return nil
}
