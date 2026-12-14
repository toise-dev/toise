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
)

// hostNameKey reduces a host name to the form a short and a full spelling of
// one machine share, so "web01" and "WEB01.example.net." meet. An address is
// not a name and yields no key: machines behind one NAT would all collide.
func hostNameKey(name string) string {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if name == "" || net.ParseIP(name) != nil {
		return ""
	}
	short, _, _ := strings.Cut(name, ".")
	return short
}

const maxTrackedProducers = 10000

const maxHostsPerProducer = 64

// conflictDetector flags several distinct values reporting under one key
// within the conflict window. Keyed by producer with host.id values, it finds
// two machines sharing one agent identity; keyed by host.id with producers, or
// by host name with host.id values, it finds one machine identity claimed twice. State is bounded so a flood of distinct producers cannot grow
// memory without limit.
type conflictDetector struct {
	mu        sync.Mutex
	now       func() time.Time
	producers map[string]*producerHosts
}

type producerHosts struct {
	seen     map[string]time.Time // hostID -> last seen
	lastWarn time.Time
}

func newConflictDetector() *conflictDetector {
	return &conflictDetector{
		now:       time.Now,
		producers: make(map[string]*producerHosts),
	}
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
		ph = &producerHosts{seen: make(map[string]time.Time)}
		d.producers[producer] = ph
	}

	if _, known := ph.seen[hostID]; known || len(ph.seen) < maxHostsPerProducer {
		ph.seen[hostID] = now
	}
	d.pruneProducerLocked(ph, now)

	live := 0
	for _, t := range ph.seen {
		if now.Sub(t) < conflictWindow {
			live++
		}
	}
	if live < 2 {
		return false, false
	}

	if ph.lastWarn.IsZero() || now.Sub(ph.lastWarn) >= conflictWindow {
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
		if now.Sub(t) < conflictWindow {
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
		if now.Sub(t) >= conflictWindow {
			delete(ph.seen, hostID)
		}
	}
}

func (d *conflictDetector) sweepLocked(now time.Time) {
	for producer, ph := range d.producers {
		for hostID, t := range ph.seen {
			if now.Sub(t) >= conflictWindow {
				delete(ph.seen, hostID)
			}
		}
		if len(ph.seen) == 0 {
			delete(d.producers, producer)
		}
	}
}
