package ingest

import (
	"fmt"
	"os"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/traverse"
)

// TestProbeEndpointScenarioImpact ingests the committed probe fixture (the exact
// bytes toise-probe --scenario endpoint emits) and proves, without a server, that
// impact from the db listener reaches orders-api-1 through resolved_endpoint.
func TestProbeEndpointScenarioImpact(t *testing.T) {
	data, err := os.ReadFile("testdata/probe/endpoint.json")
	if err != nil {
		t.Fatalf("read probe fixture: %v", err)
	}
	logs, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs(data)
	if err != nil {
		t.Fatalf("unmarshal OTLP/JSON fixture: %v", err)
	}

	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	graph := projection.New()
	eng := change.New(graph, st, change.WithRelationBuffer(time.Minute))
	recon := newEmbeddedReconciler()

	// One Batch per export, as the receiver applies it: a relation may name an
	// entity whose state comes later in the same export.
	rls := logs.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		var applyErr error
		batchErr := eng.Batch(func(b *change.Batch) {
			sls := rls.At(i).ScopeLogs()
			for j := 0; j < sls.Len() && applyErr == nil; j++ {
				recs := sls.At(j).LogRecords()
				for k := 0; k < recs.Len(); k++ {
					lr := recs.At(k)
					handled, _, rerr := routeRecord(b, lr, "")
					if rerr != nil || !handled {
						applyErr = fmt.Errorf("record %d: handled=%t: %w", k, handled, rerr)
						return
					}
					if _, _, herr := recon.handle(b, lr, "", ""); herr != nil {
						applyErr = fmt.Errorf("record %d: embedded reconcile: %w", k, herr)
						return
					}
				}
			}
		})
		if applyErr != nil {
			t.Fatal(applyErr)
		}
		if batchErr != nil {
			t.Fatalf("batch: %v", batchErr)
		}
	}

	identityVal := func(e model.Entity, key string) (string, bool) {
		for _, kv := range e.Identity {
			if kv.Key == key {
				return kv.Value.Display(), true
			}
		}
		return "", false
	}

	var listener model.Entity
	found := false
	for _, e := range graph.ListEntities(model.TypeServiceListener) {
		if v, ok := identityVal(e, "service.endpoint"); ok && v == "srv-db-1:5432/tcp" {
			listener, found = e, true
			break
		}
	}
	if !found {
		t.Fatal("service.listener service.endpoint=srv-db-1:5432/tcp not found")
	}

	var workload model.Entity
	found = false
	for _, e := range graph.ListEntities(model.TypeServiceInstance) {
		if v, ok := identityVal(e, "service.instance.id"); ok && v == "orders-api-1" {
			workload, found = e, true
			break
		}
	}
	if !found {
		t.Fatal("service.instance orders-api-1 not found")
	}

	// The endpoint is bridged from the listener at read time (resolved_endpoint);
	// the client is then reached over its stored depends_on edge, one hop further.
	impacted, _ := traverse.Impact(graph, []model.EntityID{listener.ID}, 10)
	via := map[model.EntityID]traverse.Impacted{}
	for _, im := range impacted {
		via[im.Entity.ID] = im
	}
	var endpointHit bool
	for _, im := range impacted {
		if im.Entity.Type == model.TypeNetworkEndpoint {
			endpointHit = true
			if im.Via != traverse.ViaResolvedEndpoint || im.Depth != 1 {
				t.Errorf("endpoint impacted at depth %d via %q, want 1 via %q", im.Depth, im.Via, traverse.ViaResolvedEndpoint)
			}
		}
	}
	if !endpointHit {
		t.Errorf("network.endpoint not impacted from listener (impacted=%d)", len(impacted))
	}
	im, ok := via[workload.ID]
	if !ok {
		t.Fatalf("orders-api-1 not impacted from listener (impacted=%d)", len(impacted))
	}
	if im.Via != "depends_on" || im.Depth != 2 {
		t.Errorf("orders-api-1 impacted at depth %d via %q, want 2 via depends_on", im.Depth, im.Via)
	}

	for _, e := range graph.ListEntities(model.TypeNetworkEndpoint) {
		if v, ok := identityVal(e, "server.address"); ok && v == "10.0.2.10" {
			resolved, ok := traverse.ResolveEndpoint(graph, e)
			if !ok {
				t.Fatal("network.endpoint 10.0.2.10:5432/tcp does not resolve")
			}
			if resolved.ID != listener.ID {
				t.Fatalf("resolved endpoint is %v, want the srv-db-1:5432/tcp listener", resolved.ID)
			}
			return
		}
	}
	t.Fatal("network.endpoint 10.0.2.10:5432/tcp not found")
}
