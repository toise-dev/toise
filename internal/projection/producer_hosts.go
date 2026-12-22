package projection

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

const ProducerWindow = 30 * time.Minute

const producerClockMargin = 5 * time.Minute

const producerSpeechCap = 10000

type ProducerHostClaims struct {
	SharedHost     map[string][]string
	SharedInstance map[string][]string
	Indeterminate  []string
	Heard          int
	Unattributed   int
	Newest         time.Time
	Complete       bool
	Truncated      bool
}

type ProducerWindowReader interface {
	NewestEventTime() (time.Time, bool, error)
	PruneHorizon() time.Time
	ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error
}

type producerSpeech struct {
	last         map[string]time.Time
	unattributed map[string]time.Time
	// deletedAt prevents tail replay from resurrecting an already applied delete.
	deletedAt   map[string]time.Time
	newest      time.Time
	hasNewest   bool
	complete    bool
	truncatedAt time.Time
	capacity    int
}

func newProducerSpeech() producerSpeech {
	return producerSpeech{
		last:         make(map[string]time.Time),
		unattributed: make(map[string]time.Time),
		deletedAt:    make(map[string]time.Time),
		complete:     true,
		capacity:     producerSpeechCap,
	}
}

func (s *producerSpeech) observeNewest(at time.Time) {
	if !s.hasNewest || at.After(s.newest) {
		s.newest = at
		s.hasNewest = true
	}
}

func (s *producerSpeech) prune() {
	if !s.hasNewest {
		return
	}

	cutoff := s.newest.Add(-ProducerWindow)
	for producer, last := range s.last {
		if last.Before(cutoff) {
			delete(s.last, producer)
		}
	}
	for id, observed := range s.unattributed {
		if observed.Before(cutoff) {
			delete(s.unattributed, id)
		}
	}
	for producer, deleted := range s.deletedAt {
		if deleted.Before(cutoff) {
			delete(s.deletedAt, producer)
		}
	}
}

func (s *producerSpeech) observeEntity(ee *model.EntityEvent) {
	if ee == nil {
		return
	}

	at := ee.RecordedAt
	if ee.Producer != "" {
		s.observeNewest(at)
	}
	if ee.Entity.Type != model.TypeServiceInstance {
		return
	}

	id := producerHostsIdentity(ee.Entity, "service.instance.id")
	if ee.Producer == "" {
		if id == "" {
			return
		}
		previous, known := s.unattributed[id]
		if !known && len(s.unattributed) >= s.capacity {
			s.prune()
			if len(s.unattributed) >= s.capacity {
				s.truncatedAt = s.newest
				return
			}
		}
		if !known || at.After(previous) {
			s.unattributed[id] = at
		}
		return
	}
	if id == "" || id != ee.Producer {
		return
	}

	producer := ee.Producer
	if ee.ChangeType == model.EntityDeleted {
		previous, known := s.deletedAt[producer]
		if known && at.Before(previous) {
			return
		}
		if !known {
			s.prune()
			if len(s.deletedAt) >= s.capacity {
				s.truncatedAt = s.newest
				return
			}
		}
		s.deletedAt[producer] = at
		if last, ok := s.last[producer]; ok && !last.After(at) {
			delete(s.last, producer)
		}
		return
	}

	if deleted, ok := s.deletedAt[producer]; ok && !at.After(deleted) {
		return
	}
	if last, ok := s.last[producer]; ok {
		if at.After(last) {
			s.last[producer] = at
		}
		return
	}
	if len(s.last) >= s.capacity {
		s.prune()
		if len(s.last) >= s.capacity {
			s.truncatedAt = s.newest
			return
		}
	}
	s.last[producer] = at
}

func (s *producerSpeech) observeRelation(re *model.RelationEvent) {
	if re == nil {
		return
	}
	if re.Producer != "" {
		s.observeNewest(re.RecordedAt)
	}
}

func (g *Graph) producerClockLocked() time.Time {
	if g.now != nil {
		return g.now()
	}
	return time.Now()
}

func (g *Graph) ProducerHostClaims() ProducerHostClaims {
	g.mu.RLock()
	defer g.mu.RUnlock()

	truncated := g.speech.hasNewest &&
		!g.speech.truncatedAt.Before(g.speech.newest.Add(-ProducerWindow))
	claims := ProducerHostClaims{
		SharedHost:     make(map[string][]string),
		SharedInstance: make(map[string][]string),
		Indeterminate:  make([]string, 0),
		Newest:         g.speech.newest,
		Complete:       g.speech.complete,
		Truncated:      truncated,
	}
	if g.speech.hasNewest && g.speech.newest.After(g.producerClockLocked().Add(producerClockMargin)) {
		claims.Complete = false
	}
	if !g.speech.hasNewest {
		// No event names a producer, so no window can be anchored: every
		// instance seen without one is unattributed, and the answer says so.
		claims.Unattributed = len(g.speech.unattributed)
		return claims
	}

	cutoff := g.speech.newest.Add(-ProducerWindow)
	heard := make(map[string]struct{})
	producers := make([]string, 0, len(g.speech.last))
	for producer, last := range g.speech.last {
		if last.Before(cutoff) {
			continue
		}
		heard[producer] = struct{}{}
		producers = append(producers, producer)
		claims.Heard++
	}
	sort.Strings(producers)

	for id, observed := range g.speech.unattributed {
		if observed.Before(cutoff) {
			continue
		}
		if _, ok := heard[id]; ok {
			continue
		}
		claims.Unattributed++
	}

	byHost := make(map[string][]string)
	for _, producer := range producers {
		hosts := g.producerOwnHosts(producer)
		if len(hosts) == 0 {
			claims.Indeterminate = append(claims.Indeterminate, producer)
			continue
		}
		if len(hosts) > 1 {
			claims.SharedInstance[producer] = hosts
		}
		for _, host := range hosts {
			byHost[host] = append(byHost[host], producer)
		}
	}

	for host, hostProducers := range byHost {
		if len(hostProducers) < 2 {
			continue
		}
		sort.Strings(hostProducers)
		claims.SharedHost[host] = hostProducers
	}
	return claims
}

func (g *Graph) producerOwnHosts(producer string) []string {
	instance := model.Entity{
		Type: model.TypeServiceInstance,
		Identity: []model.KeyValue{{
			Key:   "service.instance.id",
			Value: model.StringValue(producer),
		}},
	}
	id, found := g.fingerprintOwner(instance.IdentityHash())
	if !found || g.deleted[id] {
		return nil
	}
	if _, ok := g.liveEntity(id); !ok {
		return nil
	}

	unique := make(map[string]struct{})
	for relationID := range g.out[id] {
		relation, ok := g.relation(relationID)
		if !ok || relation.Type != model.RelRunsOn {
			continue
		}
		host, ok := g.liveEntity(relation.To)
		if !ok || host.Type != model.TypeHost {
			continue
		}
		hostID := producerHostsIdentity(host, "host.id")
		if hostID != "" {
			unique[hostID] = struct{}{}
		}
	}

	hosts := make([]string, 0, len(unique))
	for host := range unique {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	return hosts
}

func producerHostsIdentity(entity model.Entity, key string) string {
	for _, kv := range entity.Identity {
		if kv.Key != key {
			continue
		}
		if value := kv.Value.Str(); value != "" {
			return value
		}
	}
	return ""
}

func (g *Graph) WarmProducerWindow(ctx context.Context, r ProducerWindowReader) error {
	newest, ok, err := r.NewestEventTime()
	if err != nil {
		return fmt.Errorf("read newest event time: %w", err)
	}
	if !ok {
		g.mu.Lock()
		g.speech.complete = true
		g.mu.Unlock()
		return nil
	}

	horizon := r.PruneHorizon()

	g.mu.Lock()
	clock := g.producerClockLocked()
	ref := newest
	clockAhead := ref.After(clock.Add(producerClockMargin))
	if clockAhead {
		ref = clock
	}
	start := ref.Add(-2 * ProducerWindow)

	if g.speech.last == nil {
		g.speech.last = make(map[string]time.Time)
	}
	if g.speech.deletedAt == nil {
		g.speech.deletedAt = make(map[string]time.Time)
	}
	// Snapshot timestamps and producer-less snapshot bodies must not contaminate
	// the reconstructed journal window.
	g.speech.unattributed = make(map[string]time.Time)
	g.speech.complete = false
	g.mu.Unlock()

	err = r.ScanByTimeRange(ctx, start, ref.Add(time.Nanosecond), func(event model.Event) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case event.Entity != nil:
			g.speech.observeEntity(event.Entity)
		case event.Relation != nil:
			g.speech.observeRelation(event.Relation)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("scan producer window: %w", err)
	}

	g.mu.Lock()
	if clockAhead {
		g.speech.complete = false
	} else {
		g.speech.complete = horizon.IsZero() || !horizon.After(start)
	}
	g.mu.Unlock()
	return nil
}
