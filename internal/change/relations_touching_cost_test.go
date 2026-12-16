// relations_touching_cost_test.go guards the complexity of per-entity
// relation lookups. StaleAssertedRelations runs once for every ingested
// record, so if the lookup ever becomes proportional to the size of the
// whole graph again, ingesting a batch of a few thousand records blows
// past the 5 s OTLP deadline. The test measures bytes allocated, not
// wall-clock time, because timing is too noisy in CI.

package change

import (
	"fmt"
	"runtime"
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

// costOfLookup builds a graph containing one relation that touches the
// source process plus `unrelated` relations that do not, then returns the
// average bytes allocated per StaleAssertedRelations call for that source.
func costOfLookup(t *testing.T, unrelated int) uint64 {
	t.Helper()

	dir := t.TempDir()
	st, openErr := store.Open(dir, store.DefaultConfig())
	if openErr != nil {
		t.Fatalf("store.Open: %v", openErr)
	}
	t.Cleanup(func() {
		if cerr := st.Close(); cerr != nil {
			t.Errorf("store.Close: %v", cerr)
		}
	})

	e := New(projection.New(), st, WithClock(fixedNow))

	src := EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", "1")}}

	batchErr := e.Batch(func(b *Batch) {
		obs := EntityObservation{Type: model.TypeProcess, Identity: src.Identity, EventTime: t0, Producer: "p"}
		if _, err := b.ObserveEntity(obs); err != nil {
			t.Fatalf("ObserveEntity(source): %v", err)
		}
		dst := EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h")}}
		obs = EntityObservation{Type: model.TypeHost, Identity: dst.Identity, EventTime: t0, Producer: "p"}
		if _, err := b.ObserveEntity(obs); err != nil {
			t.Fatalf("ObserveEntity(destination): %v", err)
		}
		rel := RelationObservation{
			Type:      model.RelRunsOn,
			From:      src,
			To:        dst,
			EventTime: t0,
			Producer:  "p",
		}
		if _, _, err := b.ObserveRelation(rel); err != nil {
			t.Fatalf("ObserveRelation(source): %v", err)
		}

		for i := 0; i < unrelated; i++ {
			from := EndpointRef{Type: model.TypeProcess, Identity: []model.KeyValue{kv("pid", fmt.Sprintf("u%d", i))}}
			obs = EntityObservation{Type: model.TypeProcess, Identity: from.Identity, EventTime: t0, Producer: "p"}
			if _, err := b.ObserveEntity(obs); err != nil {
				t.Fatalf("ObserveEntity(unrelated process %d): %v", i, err)
			}
			to := EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", fmt.Sprintf("hu%d", i))}}
			obs = EntityObservation{Type: model.TypeHost, Identity: to.Identity, EventTime: t0, Producer: "p"}
			if _, err := b.ObserveEntity(obs); err != nil {
				t.Fatalf("ObserveEntity(unrelated host %d): %v", i, err)
			}
			rel = RelationObservation{
				Type:      model.RelRunsOn,
				From:      from,
				To:        to,
				EventTime: t0,
				Producer:  "p",
			}
			if _, _, err := b.ObserveRelation(rel); err != nil {
				t.Fatalf("ObserveRelation(unrelated %d): %v", i, err)
			}
		}
	})
	if batchErr != nil {
		t.Fatalf("Batch: %v", batchErr)
	}

	// The entities and relations were inserted without SetScope, so the
	// empty scope used by the calls below sees them.
	const calls = 20
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < calls; i++ {
		got := e.StaleAssertedRelations(src, "p", nil)
		if len(got) != 1 {
			t.Fatalf("StaleAssertedRelations returned %d relations, want exactly 1", len(got))
		}
	}
	runtime.ReadMemStats(&after)

	return (after.TotalAlloc - before.TotalAlloc) / calls
}

func TestRelationsTouchingCostDoesNotGrowWithTheGraph(t *testing.T) {
	small := costOfLookup(t, 200)
	large := costOfLookup(t, 4000)
	t.Logf("bytes per lookup: %d with 200 unrelated relations, %d with 4000", small, large)

	// Allow a constant slack for one-time allocations plus a generous
	// constant factor, but 20x more unrelated relations must not change
	// the cost of looking up the relations of a single entity.
	if limit := 3*small + 4096; large > limit {
		t.Fatalf("lookup cost grew with the graph: %d bytes/call with 4000 unrelated relations vs %d with 200 (limit %d); "+
			"finding the relations of one entity scans the whole graph again, and every ingested record pays for it",
			large, small, limit)
	}
}
