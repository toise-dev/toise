package ingest

import (
	"net"
	"slices"
	"strings"
	"sync"
	"time"
)

// conflictWindow must span several report cycles: two machines sharing an
// identity each re-emit on their own cadence, often minutes apart, and a window
// shorter than one cycle would see only one of them at a time.
const conflictWindow = 30 * time.Minute

// replacementWindow is how long a host name remembers the host.id values it
// was reported under. A second identity for one name within it, once the
// first has gone silent, is a machine identified anew: hardware replaced, a
// migration that changed the firmware UUID, or Windows reinstalled. The
// memory is the receiver's and does not survive a restart.
const replacementWindow = 30 * 24 * time.Hour

const conflictReasonSharedInstanceID = "shared_instance_id"

// Two further claims on one machine identity, read from the same resources.
// shared_host_id is one host.id reported by several agents: two machines
// cloned with their firmware UUID or MachineGuid, which Toise otherwise merges
// into one host without a trace. shared_host_name is one host name reported
// under several host.id values: one machine identified twice (a replacement or
// a migration while the old identity still reports), or two machines that
// share a name; it is a hint, not a proof.
const (
	conflictReasonSharedHostID   = "shared_host_id"
	conflictReasonSharedHostName = "shared_host_name"
	conflictReasonReplacedHostID = "replaced_host_id"
)

// hostNameKey reduces a host name to the form a short and a full spelling of
// one machine share, so "web01" and "WEB01.example.net." meet. An address is
// not a name and yields no key: machines behind one NAT would all collide.
// Nor is localhost, which every unnamed machine reports.
func hostNameKey(name string) string {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if name == "" || net.ParseIP(name) != nil {
		return ""
	}
	short, _, _ := strings.Cut(name, ".")
	if short == "localhost" {
		return ""
	}
	return short
}

const maxTrackedProducers = 10000

const maxHostsPerProducer = 64

// conflictDetector flags several distinct values reporting under one key
// within the conflict window. Keyed by producer with host.id values, it finds
// two machines sharing one agent identity; keyed by host.id with producers, or
// by host name with host.id values, it finds one machine identity claimed
// twice. State is bounded so a flood of distinct producers cannot grow memory
// without limit.
type conflictDetector struct {
	mu        sync.Mutex
	now       func() time.Time
	window    time.Duration
	producers map[string]*producerHosts
}

type producerHosts struct {
	seen     map[string]time.Time // hostID -> last seen
	first    map[string]time.Time // value -> first seen within the window
	lastWarn time.Time
}

func newConflictDetector() *conflictDetector {
	return newConflictDetectorWindow(conflictWindow)
}

func newConflictDetectorWindow(window time.Duration) *conflictDetector {
	return &conflictDetector{
		now:       time.Now,
		window:    window,
		producers: make(map[string]*producerHosts),
	}
}

// Claimed returns the keys reported under several values within the window.
func (d *conflictDetector) Claimed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	var keys []string
	for key, ph := range d.producers {
		live := 0
		for _, t := range ph.seen {
			if now.Sub(t) < d.window {
				live++
			}
		}
		if live >= 2 {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func (d *conflictDetector) observe(producer, hostID string) (conflicting, warn bool) {
	if producer == "" || hostID == "" {
		return false, false
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.now()

	ph, ok := d.producers[producer]
	if !ok {
		if len(d.producers) >= maxTrackedProducers {
			d.sweepLocked(now)
			if len(d.producers) >= maxTrackedProducers {
				return false, false
			}
		}
		ph = &producerHosts{
			seen:  make(map[string]time.Time),
			first: make(map[string]time.Time),
		}
		d.producers[producer] = ph
	}

	if _, known := ph.seen[hostID]; known || len(ph.seen) < maxHostsPerProducer {
		ph.seen[hostID] = now
		if _, ok := ph.first[hostID]; !ok {
			ph.first[hostID] = now
		}
	}
	d.pruneProducerLocked(ph, now)

	live := 0
	for _, t := range ph.seen {
		if now.Sub(t) < d.window {
			live++
		}
	}
	if live < 2 {
		return false, false
	}

	if ph.lastWarn.IsZero() || now.Sub(ph.lastWarn) >= d.window {
		ph.lastWarn = now
		return true, true
	}
	return true, false
}

func (d *conflictDetector) ConflictingHosts(producer string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	ph, ok := d.producers[producer]
	if !ok {
		return nil
	}

	now := d.now()
	var hosts []string
	for hostID, t := range ph.seen {
		if now.Sub(t) < d.window {
			hosts = append(hosts, hostID)
		}
	}
	if len(hosts) < 2 {
		return nil
	}
	slices.Sort(hosts)
	return hosts
}

func (d *conflictDetector) pruneProducerLocked(ph *producerHosts, now time.Time) {
	for hostID, t := range ph.seen {
		if now.Sub(t) >= d.window {
			delete(ph.seen, hostID)
			delete(ph.first, hostID)
		}
	}
}

func (d *conflictDetector) sweepLocked(now time.Time) {
	for producer, ph := range d.producers {
		for hostID, t := range ph.seen {
			if now.Sub(t) >= d.window {
				delete(ph.seen, hostID)
				delete(ph.first, hostID)
			}
		}
		if len(ph.seen) == 0 {
			delete(d.producers, producer)
		}
	}
}

// replacementLocked reports, for one key, whether its values describe one
// identity replaced by another: the value seen last (current) was seen within
// live, every other value was last seen at least live ago, and current was
// first seen after every other value was first seen. It returns current and
// the other values sorted; ok is false otherwise (fewer than two values in the
// window, two values live, or current older than another, as when a short-lived
// second identity vanished and the original carried on). Caller holds d.mu.
func (d *conflictDetector) replacementLocked(ph *producerHosts, now time.Time, live time.Duration) (current string, former []string, ok bool) {
	for value, seen := range ph.seen {
		if now.Sub(seen) >= d.window {
			continue
		}
		if current == "" || seen.After(ph.seen[current]) {
			former = append(former, current)
			current = value
		} else {
			former = append(former, value)
		}
	}
	former = slices.DeleteFunc(former, func(v string) bool { return v == "" })
	if len(former) == 0 {
		return "", nil, false
	}
	currentSeen := ph.seen[current]
	if now.Sub(currentSeen) >= live {
		return "", nil, false
	}
	currentFirst := ph.first[current]
	for _, v := range former {
		if now.Sub(ph.seen[v]) < live {
			return "", nil, false
		}
		if first, ok := ph.first[v]; ok && !currentFirst.After(first) {
			return "", nil, false
		}
	}
	slices.Sort(former)
	return current, former, true
}

// Replacement returns replacementLocked for key, under the lock.
func (d *conflictDetector) Replacement(key string, live time.Duration) (current string, former []string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ph, found := d.producers[key]
	if !found {
		return "", nil, false
	}
	return d.replacementLocked(ph, d.now(), live)
}

// Replaced returns the keys whose values describe a replacement, sorted.
func (d *conflictDetector) Replaced(live time.Duration) []string {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := d.now()
	var keys []string
	for key, ph := range d.producers {
		if _, _, ok := d.replacementLocked(ph, now, live); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}
