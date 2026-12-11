package projection

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func mkHostEntity(id model.EntityID, hostID string) model.Entity {
	return model.Entity{
		ID:       id,
		Type:     "host",
		Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(hostID)}},
	}
}

func mkEntityEvent(ct model.ChangeType, e model.Entity) model.Event {
	return model.Event{Entity: &model.EntityEvent{ChangeType: ct, Entity: e}}
}

func applyEvent(t *testing.T, g *Graph, ev model.Event) {
	t.Helper()
	g.Apply(ev)
}

// checkIndex asserts the two structural invariants of the identity index:
// every indexed fingerprint resolves to a stored entity whose identity hashes
// to it, and every live entity that uniquely owns a fingerprint is the index
// entry for that fingerprint.
func checkIndex(t *testing.T, g *Graph) {
	t.Helper()
	g.mu.RLock()
	defer g.mu.RUnlock()

	g.st.fps.Range(func(fp string, id model.EntityID) bool {
		e, ok := g.stored(id)
		if !ok {
			t.Fatalf("fingerprint %q -> %q, but no such entity is stored", fp, id)
		}
		if got := e.IdentityHash(); got != fp {
			t.Fatalf("fingerprint %q -> %q, but that entity hashes to %q", fp, id, got)
		}
		return true
	})

	livePerFP := make(map[string]int)
	g.st.ents.Range(func(_ model.EntityID, e model.Entity) bool {
		livePerFP[e.IdentityHash()]++
		return true
	})
	g.st.ents.Range(func(id model.EntityID, e model.Entity) bool {
		fp := e.IdentityHash()
		if livePerFP[fp] != 1 {
			return true
		}
		if got, _ := g.fingerprintOwner(fp); got != id {
			t.Fatalf("entity %q uniquely owns fingerprint %q, but the index maps it to %q", id, fp, got)
		}
		return true
	})
}

func TestFingerprintIndexIdentityDrift(t *testing.T) {
	for _, ct := range []model.ChangeType{
		model.EntityCreated,
		model.EntityAttributeUpdated,
		model.EntityStateChanged,
	} {
		ct := ct
		t.Run(fmt.Sprintf("%d", ct), func(t *testing.T) {
			g := New()
			applyEvent(t, g, mkEntityEvent(model.EntityCreated, mkHostEntity("x", "a")))
			applyEvent(t, g, mkEntityEvent(ct, mkHostEntity("x", "b")))

			checkIndex(t, g)

			g.mu.RLock()
			_, stale := g.fingerprintOwner(mkHostEntity("x", "a").IdentityHash())
			g.mu.RUnlock()
			if stale {
				t.Fatalf("stale fingerprint for host.id=a still indexed after %v", ct)
			}

			listed := 0
			for _, e := range g.ListEntitiesByFingerprint("") {
				if e.ID == "x" {
					listed++
				}
			}
			if listed != 1 {
				t.Fatalf("x listed %d times by fingerprint after %v, want once", listed, ct)
			}
		})
	}
}

func TestFingerprintIndexSharedDelete(t *testing.T) {
	g := New()
	applyEvent(t, g, mkEntityEvent(model.EntityCreated, mkHostEntity("x", "a")))
	applyEvent(t, g, mkEntityEvent(model.EntityCreated, mkHostEntity("y", "a")))
	applyEvent(t, g, mkEntityEvent(model.EntityDeleted, mkHostEntity("x", "a")))

	checkIndex(t, g)

	fp := mkHostEntity("y", "a").IdentityHash()
	g.mu.RLock()
	got, ok := g.fingerprintOwner(fp)
	g.mu.RUnlock()
	if !ok || got != "y" {
		t.Fatalf("byHash[%q] = %q, %v; want \"y\", true", fp, got, ok)
	}

	found := false
	for _, e := range g.ListEntitiesByFingerprint("") {
		if e.ID == "y" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ListEntitiesByFingerprint(\"\") does not contain live entity \"y\" after deleting sibling \"x\"")
	}
}

func TestFingerprintIndexRandom(t *testing.T) {
	g := New()
	r := rand.New(rand.NewPCG(7, 42))

	changeTypes := []model.ChangeType{
		model.EntityCreated,
		model.EntityAttributeUpdated,
		model.EntityStateChanged,
		model.EntityIdentityChanged,
		model.EntityDeleted,
		model.EntityUnchanged,
	}

	for i := 0; i < 5000; i++ {
		id := model.EntityID(fmt.Sprintf("id-%d", r.IntN(50)))
		hostID := fmt.Sprintf("h%d", r.IntN(10))
		ct := changeTypes[r.IntN(len(changeTypes))]

		applyEvent(t, g, mkEntityEvent(ct, mkHostEntity(id, hostID)))
		checkIndex(t, g)
	}
}
