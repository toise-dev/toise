package projection

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// hostHistoryWindow is how far back, in recorded time, the host history reaches.
const hostHistoryWindow = 30 * 24 * time.Hour

// maxHostRecords caps the number of host records kept in the history.
const maxHostRecords = 50000

// hostRecord tracks one host.id over the history window.
type hostRecord struct {
	Key     string    `json:"k"`           // model.HostNameKey of the last host.name seen
	First   time.Time `json:"f"`           // earliest recorded time seen for this host.id
	Last    time.Time `json:"l"`           // latest recorded time seen
	Deleted time.Time `json:"d,omitempty"` // recorded time of the delete, zero while live
}

// hostHistory is a deterministic, replayable history of host entities.
type hostHistory struct {
	byID      map[string]*hostRecord // host.id -> record
	newest    time.Time              // latest recorded time observed, the window's anchor
	lastPrune time.Time              // newest at the time of the last pruning pass
	cache     atomic.Pointer[HostNameClaims]
	computes  atomic.Int64
}

// newHostHistory returns an empty host history.
func newHostHistory() *hostHistory {
	return &hostHistory{byID: map[string]*hostRecord{}}
}

// observe records one entity event into the history, anchored at the event's
// recorded time. For a delete, e may carry the stored body of the entity so
// that a body-less delete still names its host.
func (h *hostHistory) observe(ct model.ChangeType, e model.Entity, recorded time.Time) {
	if e.Type != model.TypeHost {
		return
	}
	h.cache.Store(nil)
	id := ""
	for _, kv := range e.Identity {
		if kv.Key == "host.id" && kv.Value.Str() != "" {
			id = kv.Value.Str()
			break
		}
	}
	if id == "" {
		return
	}
	t := recorded
	if t.After(h.newest) {
		h.newest = t
	}
	if ct == model.EntityDeleted {
		r, ok := h.byID[id]
		if !ok {
			// A delete for an unknown host.id still creates a dead record so
			// that a later merged snapshot cannot resurrect it as live.
			r = &hostRecord{First: t, Last: t}
			for _, kv := range e.Attributes {
				if kv.Key == "host.name" {
					if key := model.HostNameKey(kv.Value.Str()); key != "" {
						r.Key = key
					}
					break
				}
			}
			if !h.makeRoom() {
				return
			}
			h.byID[id] = r
		}
		r.Deleted = t
		if t.After(r.Last) {
			r.Last = t
		}
	} else {
		r, ok := h.byID[id]
		if !ok {
			r = &hostRecord{First: t, Last: t}
			for _, kv := range e.Attributes {
				if kv.Key == "host.name" {
					if key := model.HostNameKey(kv.Value.Str()); key != "" {
						r.Key = key
					}
					break
				}
			}
			if !h.makeRoom() {
				return
			}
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
			for _, kv := range e.Attributes {
				if kv.Key == "host.name" {
					if key := model.HostNameKey(kv.Value.Str()); key != "" {
						r.Key = key
					}
					break
				}
			}
		}
	}
	if h.newest.Sub(h.lastPrune) >= time.Hour {
		h.prune()
	}
}

// makeRoom ensures there is room to insert one more record. It first drops
// deleted records, oldest Deleted first. It reports whether room was made;
// when every record is live, nothing is dropped and it reports false.
func (h *hostHistory) makeRoom() bool {
	if len(h.byID) < maxHostRecords {
		return true
	}
	type dead struct {
		id string
		at time.Time
	}
	var deads []dead
	for id, r := range h.byID {
		if !r.Deleted.IsZero() {
			deads = append(deads, dead{id: id, at: r.Deleted})
		}
	}
	slices.SortFunc(deads, func(a, b dead) int {
		switch {
		case a.at.Before(b.at):
			return -1
		case a.at.After(b.at):
			return 1
		}
		// Ties break on the id, so every replica drops the same records.
		return strings.Compare(a.id, b.id)
	})
	for _, d := range deads {
		if len(h.byID) < maxHostRecords {
			break
		}
		delete(h.byID, d.id)
	}
	return len(h.byID) < maxHostRecords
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

// claimsCached returns the cached claims, computing them on the first call.
// Concurrent readers may compute duplicate equal results; storing either is safe.
func (h *hostHistory) claimsCached() HostNameClaims {
	if c := h.cache.Load(); c != nil {
		return *c
	}
	c := h.claims()
	h.computes.Add(1)
	h.cache.Store(&c)
	return c
}

// deletedHost pairs a host deleted within the window with its id.
type deletedHost struct {
	id    string
	key   string
	first time.Time
}

// HostNameClaims returns the claims under the read lock. The returned maps and
// slices are shared and must not be modified.
func (g *Graph) HostNameClaims() HostNameClaims {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.hosts.claimsCached()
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
		if r == nil || id == "" {
			continue
		}
		merged[id] = r
	}
	for id, r := range g.hosts.byID {
		if r == nil || id == "" {
			continue
		}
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
	g.hosts.makeRoom()
	g.hosts.cache.Store(nil)
	return nil
}
