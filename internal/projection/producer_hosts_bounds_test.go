package projection

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func TestProducerClockAheadDoesNotEvictOthers(t *testing.T) {
	t.Run("event time ahead", func(t *testing.T) {
		g := New()
		g.speech = newProducerSpeech()

		var journal producerHostsTestJournal
		journal.add(t0, producerHostsTestHost(
			"entity-h-clone", "h-clone", "", model.EntityCreated,
		))

		journal.add(t0.Add(1*time.Minute), producerHostsTestInstance(
			"entity-a1", "a1", "a1", model.EntityCreated,
		))
		journal.add(t0.Add(2*time.Minute), producerHostsTestRunsOn(
			"relation-a1", "entity-a1", "entity-h-clone", "a1",
		))
		journal.add(t0.Add(3*time.Minute), producerHostsTestInstance(
			"entity-a1", "a1", "a1", model.EntityUnchanged,
		))

		journal.add(t0.Add(4*time.Minute), producerHostsTestInstance(
			"entity-a2", "a2", "a2", model.EntityCreated,
		))
		journal.add(t0.Add(5*time.Minute), producerHostsTestRunsOn(
			"relation-a2", "entity-a2", "entity-h-clone", "a2",
		))
		journal.add(t0.Add(6*time.Minute), producerHostsTestInstance(
			"entity-a2", "a2", "a2", model.EntityUnchanged,
		))

		journal.add(t0.Add(10*time.Minute), producerHostsTestInstance(
			"entity-liar", "liar", "liar", model.EntityCreated,
		))
		journal.events[len(journal.events)-1].Entity.EventTime = t0.Add(24 * time.Hour)

		applyProducerHostsTestJournal(g, journal.events)

		got := g.ProducerHostClaims().SharedHost["h-clone"]
		if len(got) != 2 || got[0] != "a1" || got[1] != "a2" {
			t.Fatalf("SharedHost[h-clone] = %v, want [a1 a2]", got)
		}
	})

	t.Run("recorded at ahead of server clock", func(t *testing.T) {
		g := New()
		g.speech = newProducerSpeech()
		g.SetClock(func() time.Time { return t0 })

		var journal producerHostsTestJournal
		journal.add(t0.Add(2*time.Hour), producerHostsTestInstance(
			"entity-future", "future", "future", model.EntityCreated,
		))
		journal.events[0].Entity.EventTime = t0

		applyProducerHostsTestJournal(g, journal.events)

		if g.ProducerHostClaims().Complete {
			t.Fatal("Complete = true, want false for a server timestamp ahead of the clock")
		}
	})
}

func TestProducerDeletedAtStaysBounded(t *testing.T) {
	t.Run("old entries leave the window", func(t *testing.T) {
		g := New()
		g.speech = newProducerSpeech()
		g.speech.capacity = 3

		for i := 0; i < 10; i++ {
			producer := string(rune('a' + i))
			at := t0.Add(time.Duration(i) * 40 * time.Minute)

			var journal producerHostsTestJournal
			journal.add(at, producerHostsTestInstance(
				"entity-"+producer,
				producer,
				producer,
				model.EntityDeleted,
			))
			applyProducerHostsTestJournal(g, journal.events)

			if len(g.speech.deletedAt) > 3 {
				t.Fatalf("step %d: len(deletedAt) = %d, want at most 3", i, len(g.speech.deletedAt))
			}
		}
	})

	t.Run("full capacity refuses and truncates", func(t *testing.T) {
		g := New()
		g.speech = newProducerSpeech()
		g.speech.capacity = 3

		for i := 0; i < 10; i++ {
			producer := string(rune('a' + i))
			at := t0.Add(time.Duration(i) * time.Minute)

			var journal producerHostsTestJournal
			journal.add(at, producerHostsTestInstance(
				"entity-"+producer,
				producer,
				producer,
				model.EntityDeleted,
			))
			applyProducerHostsTestJournal(g, journal.events)

			if len(g.speech.deletedAt) > 3 {
				t.Fatalf("step %d: len(deletedAt) = %d, want at most 3", i, len(g.speech.deletedAt))
			}
		}

		if !g.ProducerHostClaims().Truncated {
			t.Fatal("Truncated = false, want true after deletedAt refusals")
		}
	})
}

func TestNewProducerEntersOnceOldOnesLeaveTheWindow(t *testing.T) {
	g := New()
	g.speech = newProducerSpeech()
	g.speech.capacity = 2

	apply := func(at time.Time, event model.Event) {
		var journal producerHostsTestJournal
		journal.add(at, event)
		applyProducerHostsTestJournal(g, journal.events)
	}

	apply(t0, producerHostsTestInstance(
		"entity-p1", "p1", "p1", model.EntityCreated,
	))
	apply(t0, producerHostsTestInstance(
		"entity-p2", "p2", "p2", model.EntityCreated,
	))
	apply(t0.Add(1*time.Minute), producerHostsTestInstance(
		"entity-p3", "p3", "p3", model.EntityCreated,
	))

	claims := g.ProducerHostClaims()
	if !claims.Truncated {
		t.Fatal("Truncated = false after refusing p3, want true")
	}
	if claims.Heard != 2 {
		t.Fatalf("Heard = %d after refusing p3, want 2", claims.Heard)
	}

	apply(t0.Add(40*time.Minute), producerHostsTestInstance(
		"entity-p1", "p1", "p1", model.EntityUnchanged,
	))
	apply(t0.Add(41*time.Minute), producerHostsTestInstance(
		"entity-p3", "p3", "p3", model.EntityUnchanged,
	))

	claims = g.ProducerHostClaims()
	if claims.Heard != 2 {
		t.Fatalf("Heard = %d after pruning p2, want 2", claims.Heard)
	}
	foundP3 := false
	for _, producer := range claims.Indeterminate {
		if producer == "p3" {
			foundP3 = true
			break
		}
	}
	if !foundP3 {
		t.Fatalf("Indeterminate = %v, want p3 to be heard", claims.Indeterminate)
	}
	if claims.Truncated {
		t.Fatal("Truncated = true after the refusal left the window, want false")
	}
}
