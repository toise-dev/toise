package change

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

const (
	prodP = "11111111-2222-4333-8444-555555555555"
	prodQ = "99999999-2222-4333-8444-555555555555"
	prodZ = "77777777-2222-4333-8444-555555555555"
)

func seenMap(t *testing.T, e *Engine) map[string]time.Time {
	t.Helper()
	m := make(map[string]time.Time)
	for _, s := range e.ProducerLastSeen() {
		m[s.Producer+"|"+s.Scope] = s.LastSeen
	}
	return m
}

func TestProducerLastSeenUpdatedByObservation(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	obs := EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "host-1")},
		Producer:  prodP,
		Interval:  time.Minute,
		EventTime: time.Date(2020, 6, 1, 0, 0, 0, 0, time.UTC),
	}
	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, oerr := b.ObserveEntity(obs); oerr != nil {
			t.Fatalf("observe: %v", oerr)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	m := seenMap(t, e)
	if len(m) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(m))
	}
	if got, ok := m[prodP+"|test/method-a"]; !ok {
		t.Fatalf("missing entry for producer P in scope test/method-a: %v", m)
	} else if !got.Equal(clock.t) {
		t.Fatalf("LastSeen = %v, want %v (engine clock, not EventTime)", got, clock.t)
	}

	clock.advance(10 * time.Second)
	err = e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, oerr := b.ObserveEntity(obs); oerr != nil {
			t.Fatalf("observe: %v", oerr)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	m = seenMap(t, e)
	if len(m) != 1 {
		t.Fatalf("expected 1 entry after re-observe, got %d", len(m))
	}
	if got := m[prodP+"|test/method-a"]; !got.Equal(clock.t) {
		t.Fatalf("LastSeen = %v, want %v", got, clock.t)
	}
}

func TestProducerLastSeenOneSeriesPerMethod(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	obsA := EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "host-1")},
		Producer: prodP,
		Interval: time.Minute,
	}
	obsB := EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "host-2")},
		Producer: prodP,
		Interval: time.Minute,
	}
	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, err := b.ObserveEntity(obsA); err != nil {
			t.Fatalf("observe A: %v", err)
		}
		b.SetScope("test/method-b")
		if _, err := b.ObserveEntity(obsB); err != nil {
			t.Fatalf("observe B: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	m := seenMap(t, e)
	if len(m) != 2 {
		t.Fatalf("expected 2 entries, got %d: %v", len(m), m)
	}
	for _, key := range []string{prodP + "|test/method-a", prodP + "|test/method-b"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing entry %q: %v", key, m)
		}
	}
}

func TestProducerLastSeenLeavesWithItsLastReference(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-1")},
			Producer: prodP,
			Interval: time.Minute,
		}); err != nil {
			t.Fatalf("observe P: %v", err)
		}
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-2")},
			Producer: prodQ,
			Interval: time.Hour,
		}); err != nil {
			t.Fatalf("observe Q: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	m := seenMap(t, e)
	if len(m) != 2 {
		t.Fatalf("expected 2 entries before sweep, got %d: %v", len(m), m)
	}

	clock.advance(5 * time.Minute)
	if _, err := e.Sweep(); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	m = seenMap(t, e)
	if _, ok := m[prodP+"|test/method-a"]; ok {
		t.Fatalf("entry for producer P should be gone after sweep: %v", m)
	}
	if _, ok := m[prodQ+"|test/method-a"]; !ok {
		t.Fatalf("entry for producer Q should remain after sweep: %v", m)
	}
}

func TestProducerLastSeenReseededByRestoreLiveness(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	observedAt := clock.t
	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-1")},
			Producer: prodP,
			Interval: time.Minute,
		}); err != nil {
			t.Fatalf("observe P: %v", err)
		}
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-2")},
			Producer: prodZ,
			Interval: 0,
		}); err != nil {
			t.Fatalf("observe Z: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob: %v", err)
	}

	clock2 := &contestedClock{t: observedAt}
	e2 := New(projection.New(), &fakeAppender{}, WithClock(clock2.now))
	if err := e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness: %v", err)
	}

	m := seenMap(t, e2)
	got, ok := m[prodP+"|test/method-a"]
	if !ok {
		t.Fatalf("restored engine missing entry for producer P: %v", m)
	}
	if !got.Equal(observedAt) {
		t.Fatalf("LastSeen = %v, want %v", got, observedAt)
	}
	// A zero-interval reference yields no deadline to derive a time from, but
	// the persisted table records when Z actually spoke, so Z is restored too.
	if z, ok := m[prodZ+"|test/method-a"]; !ok || z.Sub(observedAt) > time.Second || observedAt.Sub(z) > time.Second {
		t.Fatalf("zero-interval producer Z: got %v (present=%v), want its observation time %v", z, ok, observedAt)
	}
}

func TestProducerLastSeenNotMovedByRestartFloor(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	observedAt := clock.t
	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-1")},
			Producer: prodP,
			Interval: time.Minute,
		}); err != nil {
			t.Fatalf("observe P: %v", err)
		}
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-2")},
			Producer: prodZ,
			Interval: 0,
		}); err != nil {
			t.Fatalf("observe Z: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob: %v", err)
	}

	// A restart two hours after the observation: the restart floor moves the
	// stored deadlines forward, but the reseeded "last spoke" must not move
	// with them.
	clock2 := &contestedClock{t: observedAt.Add(2 * time.Hour)}
	e2 := New(projection.New(), &fakeAppender{}, WithClock(clock2.now))
	if err := e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness: %v", err)
	}

	m := seenMap(t, e2)
	got, ok := m[prodP+"|test/method-a"]
	if !ok {
		t.Fatalf("restored engine missing entry for producer P: %v", m)
	}
	if diff := got.Sub(observedAt); diff < -time.Second || diff > time.Second {
		t.Fatalf("LastSeen = %v, want %v (the observation time, not the restart time)", got, observedAt)
	}
	// A zero-interval reference yields no deadline to derive a time from, but
	// the persisted table records when Z actually spoke, so Z is restored too.
	if z, ok := m[prodZ+"|test/method-a"]; !ok || z.Sub(observedAt) > time.Second || observedAt.Sub(z) > time.Second {
		t.Fatalf("zero-interval producer Z: got %v (present=%v), want its observation time %v", z, ok, observedAt)
	}
}

func TestProducerLastSeenSurvivesTwoRestarts(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	observedAt := clock.t
	err := e.Batch(func(b *Batch) {
		b.SetScope("test/method-a")
		if _, err := b.ObserveEntity(EntityObservation{
			Type:     model.TypeHost,
			Identity: []model.KeyValue{kv("host.id", "host-1")},
			Producer: prodP,
			Interval: time.Minute,
		}); err != nil {
			t.Fatalf("observe P: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}

	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob: %v", err)
	}

	// First restart two hours after the observation. The deadlines in the
	// snapshot engine 2 writes are floored at this restart's now, so a
	// deadline-derived seed would land near this instant after a second
	// restart.
	clock2 := &contestedClock{t: observedAt.Add(2 * time.Hour)}
	e2 := New(projection.New(), &fakeAppender{}, WithClock(clock2.now))
	if err = e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness: %v", err)
	}

	blob2, err := e2.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob on engine 2: %v", err)
	}

	// Second restart four hours after the observation: the exact last-spoke
	// time must survive both hops.
	clock3 := &contestedClock{t: observedAt.Add(4 * time.Hour)}
	e3 := New(projection.New(), &fakeAppender{}, WithClock(clock3.now))
	if err = e3.RestoreLiveness(blob2); err != nil {
		t.Fatalf("RestoreLiveness on engine 3: %v", err)
	}

	m := seenMap(t, e3)
	got, ok := m[prodP+"|test/method-a"]
	if !ok {
		t.Fatalf("restored engine missing entry for producer P: %v", m)
	}
	if diff := got.Sub(observedAt); diff < -time.Second || diff > time.Second {
		t.Fatalf("LastSeen = %v, want %v (the observation time across two restarts)", got, observedAt)
	}
}

func TestLegacyRelDeadlinesSeedNoAnonymousSpeaker(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	deadline := clock.t.Add(time.Minute)
	blob := []byte(`{
		"rel_deadlines": {"rel-1": "` + deadline.Format(time.RFC3339Nano) + `"},
		"rel_intervals": {"rel-1": 60000000000}
	}`)

	if err := e.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness: %v", err)
	}

	m := seenMap(t, e)
	if _, ok := m["|"]; ok {
		t.Fatalf("legacy rel_deadlines seeded the anonymous speaker key: %v", m)
	}
	for key := range m {
		if strings.HasPrefix(key, "|") || strings.HasSuffix(key, "|") {
			t.Fatalf("legacy rel_deadlines seeded an entry with an empty producer: %q in %v", key, m)
		}
	}
}

func TestPersistedLastSpokeSkipsSpeakersWithoutReferences(t *testing.T) {
	clock := &contestedClock{t: time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)}
	e := New(projection.New(), &fakeAppender{}, WithClock(clock.now))

	live := refKey("11111111-2222-4333-8444-555555555555", "test/method-a")
	gone := refKey("99999999-2222-4333-8444-555555555555", "test/method-a")
	zero := refKey("88888888-2222-4333-8444-555555555555", "test/method-a")
	spokeAt := time.Date(2025, 2, 28, 23, 59, 0, 0, time.UTC)
	snap := livenessSnapshot{
		SpeakerKeys:  true,
		Refs:         map[string]map[string]time.Time{"e1": {live: clock.t.Add(time.Minute)}},
		RefIntervals: map[string]map[string]time.Duration{"e1": {live: time.Minute}},
		LastSpoke: map[string]time.Time{
			live: spokeAt,
			gone: spokeAt.Add(-time.Hour),
			zero: {},
		},
	}
	blob, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err = e.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness: %v", err)
	}

	m := seenMap(t, e)
	if got, ok := m["11111111-2222-4333-8444-555555555555|test/method-a"]; !ok || !got.Equal(spokeAt) {
		t.Fatalf("speaker with references: got %v (present=%v), want %v", got, ok, spokeAt)
	}
	if _, ok := m["99999999-2222-4333-8444-555555555555|test/method-a"]; ok {
		t.Fatalf("a speaker without references must not come back from the persisted table: %v", m)
	}
	if _, ok := m["88888888-2222-4333-8444-555555555555|test/method-a"]; ok {
		t.Fatalf("a zero persisted time must not seed an entry: %v", m)
	}
}
