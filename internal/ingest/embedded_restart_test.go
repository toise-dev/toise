package ingest

import (
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/projection"
)

var (
	restartIfA = map[string]string{
		"network.device.id":      "mac:AA",
		"network.interface.name": "Gi1/0/1",
	}
	restartIfB = map[string]string{
		"network.device.id":      "mac:AA",
		"network.interface.name": "Bridge-Aggregation1",
	}
	restartNbID = map[string]string{
		"network.device.id": "mac:AA",
		"toise.mac":         "11-22-33-44-55-66",
	}
)

const restartScope = "senhub-agent/snmp-fdb"

// newRestartEngine builds a fresh graph and engine wired like the receiver's.
func newRestartEngine() (*projection.Graph, *change.Engine) {
	g := projection.New()
	eng := change.New(g, &failingAppender{}, change.WithRelationBuffer(30*time.Second))
	return g, eng
}

// restartEmit drives one export (one ResourceLogs, one ScopeLogs) through the
// exact path the receiver uses: a single engine.Batch, each record routed then
// handed to the reconciler.
func restartEmit(t *testing.T, eng *change.Engine, recon *embeddedReconciler, producer string, recs func(sl plog.ScopeLogs)) {
	t.Helper()
	logs := plog.NewLogs()
	rl := logs.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(resAttrProducer, producer)
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName(restartScope)
	recs(sl)
	err := eng.Batch(func(b *change.Batch) {
		b.SetScope(restartScope)
		lrs := sl.LogRecords()
		for i := 0; i < lrs.Len(); i++ {
			lr := lrs.At(i)
			if _, _, err := routeRecordVocab(b, lr, producer, true); err != nil {
				t.Fatalf("route: %v", err)
			}
			if _, _, err := recon.handleVocab(b, lr, producer, restartScope, true); err != nil {
				t.Fatalf("reconcile: %v", err)
			}
		}
	})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
}

// restartNeighborTargets collects the interface names targeted by neighbor_of
// edges in the projection.
func restartNeighborTargets(g *projection.Graph) map[string]bool {
	out := map[string]bool{}
	for _, ev := range g.SnapshotEvents(time.Now()) {
		if ev.Relation == nil || ev.Relation.Relation.Type != "neighbor_of" {
			continue
		}
		ent, ok, _ := g.GetEntity(ev.Relation.Relation.To)
		if !ok {
			continue
		}
		for _, kv := range ent.Identity {
			if kv.Key == "network.interface.name" {
				out[kv.Value.Str()] = true
			}
		}
	}
	return out
}

func restartAssertTargets(t *testing.T, g *projection.Graph, want ...string) {
	t.Helper()
	got := restartNeighborTargets(g)
	if len(got) != len(want) {
		t.Fatalf("targets = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Fatalf("targets = %v, want %v", got, want)
		}
	}
}

func TestEmbeddedMoveAfterRestartRetractsTheOldEdge(t *testing.T) {
	g, eng := newRestartEngine()
	recon1 := newEmbeddedReconciler()
	restartEmit(t, eng, recon1, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfA},
		})
	})

	// A restart: the reconciler's memory is lost, the engine's references keep.
	recon2 := newEmbeddedReconciler()
	restartEmit(t, eng, recon2, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfB},
		})
	})
	restartAssertTargets(t, g, "Bridge-Aggregation1")
}

func TestEmbeddedFirstEmitAfterRestartKeepsListedEdges(t *testing.T) {
	g, eng := newRestartEngine()
	recon1 := newEmbeddedReconciler()
	restartEmit(t, eng, recon1, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfA},
		})
	})

	// A fresh reconciler re-lists the same edge: nothing must be removed.
	recon2 := newEmbeddedReconciler()
	restartEmit(t, eng, recon2, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfA},
		})
	})
	restartAssertTargets(t, g, "Gi1/0/1")
}

func TestEmbeddedRestartDoesNotRetractAnotherProducersEdge(t *testing.T) {
	g, eng := newRestartEngine()
	reconA1 := newEmbeddedReconciler()
	restartEmit(t, eng, reconA1, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfA},
		})
	})
	reconA2 := newEmbeddedReconciler()
	restartEmit(t, eng, reconA2, "agent-2", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfA},
		})
	})

	// agent-1 restarts and moves the neighbor; agent-2 still asserts the old
	// edge, so it must survive.
	reconB1 := newEmbeddedReconciler()
	restartEmit(t, eng, reconB1, "agent-1", func(sl plog.ScopeLogs) {
		addEntityState(sl, "network.interface", restartIfA, nil)
		addEntityState(sl, "network.interface", restartIfB, nil)
		addEntityState(sl, "network.neighbor", restartNbID, []embRel{
			{"neighbor_of", "network.interface", restartIfB},
		})
	})
	restartAssertTargets(t, g, "Gi1/0/1", "Bridge-Aggregation1")
}

func TestEmbeddedRestartReplicasAgree(t *testing.T) {
	moves := []map[string]string{restartIfA, restartIfB, restartIfA}
	runReplica := func(freshEachEmit bool) map[string]bool {
		g, eng := newRestartEngine()
		recon := newEmbeddedReconciler()
		for _, target := range moves {
			if freshEachEmit {
				recon = newEmbeddedReconciler()
			}
			restartEmit(t, eng, recon, "agent-1", func(sl plog.ScopeLogs) {
				addEntityState(sl, "network.interface", restartIfA, nil)
				addEntityState(sl, "network.interface", restartIfB, nil)
				addEntityState(sl, "network.neighbor", restartNbID, []embRel{
					{"neighbor_of", "network.interface", target},
				})
			})
		}
		return restartNeighborTargets(g)
	}

	one := runReplica(false)
	two := runReplica(true)
	if len(one) != 1 || !one["Gi1/0/1"] {
		t.Fatalf("replica 1 targets = %v, want [Gi1/0/1]", one)
	}
	if len(two) != len(one) {
		t.Fatalf("replicas disagree: %v vs %v", one, two)
	}
	for k := range one {
		if !two[k] {
			t.Fatalf("replicas disagree: %v vs %v", one, two)
		}
	}
}
