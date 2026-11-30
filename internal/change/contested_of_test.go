package change

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func TestContestedDisplayNamesOfAlternation(t *testing.T) {
	e, clock := contestedEngine(t)
	interval := time.Hour

	contestedObserve(t, e, "h1", "model-a", interval)
	clock.advance(10 * time.Minute)
	contestedObserve(t, e, "h1", "model-b", interval)
	clock.advance(10 * time.Minute)
	contestedObserve(t, e, "h1", "model-a", interval)

	id, ok := e.graph.ResolveIdentity(model.TypeHost, map[string]string{"host.id": "h1"})
	if !ok {
		t.Fatal("identity h1 not resolved")
	}
	got := e.ContestedDisplayNamesOf(id)
	want := []string{"model-a", "model-b"}
	if len(got) != len(want) {
		t.Fatalf("ContestedDisplayNamesOf = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ContestedDisplayNamesOf = %v, want %v", got, want)
		}
	}
}

func TestContestedDisplayNamesOfStable(t *testing.T) {
	e, clock := contestedEngine(t)
	interval := time.Hour

	contestedObserve(t, e, "h1", "model-a", interval)
	clock.advance(10 * time.Minute)
	contestedObserve(t, e, "h1", "model-a", interval)

	id, ok := e.graph.ResolveIdentity(model.TypeHost, map[string]string{"host.id": "h1"})
	if !ok {
		t.Fatal("identity h1 not resolved")
	}
	if got := e.ContestedDisplayNamesOf(id); got != nil {
		t.Fatalf("ContestedDisplayNamesOf = %v, want nil", got)
	}
}

func TestContestedDisplayNamesOfSingleRename(t *testing.T) {
	e, clock := contestedEngine(t)
	interval := time.Hour

	contestedObserve(t, e, "h1", "model-a", interval)
	clock.advance(10 * time.Minute)
	contestedObserve(t, e, "h1", "model-b", interval)

	id, ok := e.graph.ResolveIdentity(model.TypeHost, map[string]string{"host.id": "h1"})
	if !ok {
		t.Fatal("identity h1 not resolved")
	}
	if got := e.ContestedDisplayNamesOf(id); got != nil {
		t.Fatalf("ContestedDisplayNamesOf = %v, want nil", got)
	}
}

func TestContestedDisplayNamesOfUnknownID(t *testing.T) {
	e, _ := contestedEngine(t)
	if got := e.ContestedDisplayNamesOf(model.EntityID("nope")); got != nil {
		t.Fatalf("ContestedDisplayNamesOf = %v, want nil", got)
	}
}
