package ingest

import (
	"slices"
	"sync"
	"time"
)

// conflictWindow must span several report cycles: two machines sharing an
// identity each re-emit on their own cadence, often minutes apart, and a window
// shorter than one cycle would see only one of them at a time.
const conflictWindow = 30 * time.Minute

const conflictReasonSharedInstanceID = "shared_instance_id"

// conflictReasonSharedHostID is one host.id reported by several agents: two
// machines cloned with their firmware UUID or MachineGuid, which Toise
// otherwise holds as one host without a trace.
const conflictReasonSharedHostID = "shared_host_id"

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
		ph = &producerHosts{seen: make(map[string]time.Time)}
		d.producers[producer] = ph
	}

	if _, known := ph.seen[hostID]; known || len(ph.seen) < maxHostsPerProducer {
		ph.seen[hostID] = now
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
		}
	}
}

func (d *conflictDetector) sweepLocked(now time.Time) {
	for producer, ph := range d.producers {
		for hostID, t := range ph.seen {
			if now.Sub(t) >= d.window {
				delete(ph.seen, hostID)
			}
		}
		if len(ph.seen) == 0 {
			delete(d.producers, producer)
		}
	}
}
