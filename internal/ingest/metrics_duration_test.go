package ingest

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/tenant"
)

// histCount reads one duration histogram series' sample count through the
// collectors, the histogram counterpart of counter(). The counters share the
// collector list and carry no dto.Histogram, so the nil check skips them.
func histCount(t *testing.T, m *Metrics, name string, labels ...string) uint64 {
	t.Helper()
	suffix := ""
	for _, l := range labels {
		suffix += "|" + l
	}
	for _, c := range m.Collectors() {
		ch := make(chan prometheus.Metric, 64)
		c.Collect(ch)
		close(ch)
		for pm := range ch {
			var d dto.Metric
			if err := pm.Write(&d); err != nil {
				t.Fatal(err)
			}
			if d.GetHistogram() == nil {
				continue
			}
			key := pm.Desc().String()
			for _, l := range d.GetLabel() {
				key += "|" + l.GetValue()
			}
			if strings.Contains(key, name) && strings.HasSuffix(key, suffix) {
				return d.GetHistogram().GetSampleCount()
			}
		}
	}
	t.Fatalf("no series %s%s", name, suffix)
	return 0
}

// TestIngestDurationsAreMeasuredPerExportAndPerTenantBatch is the incident this
// metric answers: a client hit DeadlineExceeded while the server applied the
// export anyway, and nothing could say how long the server took. One export
// must land one export observation whatever its outcome, and one batch
// observation per producer, attributed to that producer's tenant.
func TestIngestDurationsAreMeasuredPerExportAndPerTenantBatch(t *testing.T) {
	base := t.TempDir()
	var mu sync.Mutex
	engines := map[string]*change.Engine{}
	engineFor := func(id string) (*change.Engine, error) {
		mu.Lock()
		defer mu.Unlock()
		if e, ok := engines[id]; ok {
			return e, nil
		}
		st, err := store.Open(filepath.Join(base, id), store.DefaultConfig())
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = st.Close() })
		engines[id] = change.New(projection.New(), st, change.WithClock(func() time.Time { return t0 }))
		return engines[id], nil
	}

	m := NewMetrics()
	rec := NewRoutedReceiver(engineFor, nil, m, false, nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = rec.Serve(lis) }()
	t.Cleanup(rec.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := plogotlp.NewGRPCClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// One export, two tenants: two ResourceLogs, so two engine.Batch calls.
	ld := plog.NewLogs()
	rlA := ld.ResourceLogs().AppendEmpty()
	rlA.Resource().Attributes().PutStr(tenant.ResourceAttr, "acme")
	entityRecord(rlA.ScopeLogs().AppendEmpty(), evEntityState, model.TypeHost, map[string]string{"host.id": "h-acme"}, nil)

	rlB := ld.ResourceLogs().AppendEmpty()
	rlB.Resource().Attributes().PutStr(tenant.ResourceAttr, "globex")
	entityRecord(rlB.ScopeLogs().AppendEmpty(), evEntityState, model.TypeHost, map[string]string{"host.id": "h-globex"}, nil)

	if _, err := client.Export(ctx, plogotlp.NewExportRequestFromLogs(ld)); err != nil {
		t.Fatalf("export: %v", err)
	}

	const exportDur = "toise_ingest_export_duration_seconds"
	if got := histCount(t, m, exportDur); got != 1 {
		t.Errorf("export_duration samples = %d, want 1 (one observation per export, whatever its outcome)", got)
	}
	const batchDur = "toise_ingest_batch_duration_seconds"
	if got := histCount(t, m, batchDur, "acme"); got != 1 {
		t.Errorf("batch_duration{tenant=acme} samples = %d, want 1", got)
	}
	if got := histCount(t, m, batchDur, "globex"); got != 1 {
		t.Errorf("batch_duration{tenant=globex} samples = %d, want 1", got)
	}
}

// TestBatchDurationSeriesExistsAtZeroForEnsuredTenant pins the same property
// the counters have: a tenant seen once must read as a measured zero, not as an
// absent series — an absence could mean the tenant never existed OR that the
// instrument is broken, and the reader cannot tell which.
func TestBatchDurationSeriesExistsAtZeroForEnsuredTenant(t *testing.T) {
	m := NewMetrics()
	m.ensure("acme")
	if got := histCount(t, m, "toise_ingest_batch_duration_seconds", "acme"); got != 0 {
		t.Errorf("batch_duration{tenant=acme} samples = %d, want 0 (a measured zero, not an absent series)", got)
	}
}

// TestDurationObserversAreNilSafe: a nil *Metrics counts nothing, like every
// other method, so a receiver built without metrics must not panic here either.
func TestDurationObserversAreNilSafe(t *testing.T) {
	var m *Metrics
	m.observeExport(time.Second)
	m.observeBatch("x", time.Second)
}

// TestExportDurationIsObservedForARefusedExport: the client's deadline runs
// for a refused export too, so the export duration must be observed for it.
func TestExportDurationIsObservedForARefusedExport(t *testing.T) {
	base := t.TempDir()
	engineFor := func(id string) (*change.Engine, error) {
		st, err := store.Open(filepath.Join(base, id), store.DefaultConfig())
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = st.Close() })
		return change.New(projection.New(), st, change.WithClock(func() time.Time { return t0 })), nil
	}

	m := NewMetrics()
	rec := NewRoutedReceiver(engineFor, nil, m, false, nil)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = rec.Serve(lis) }()
	t.Cleanup(rec.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client := plogotlp.NewGRPCClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// An invalid tenant header makes the receiver refuse the export.
	ctx = metadata.AppendToOutgoingContext(ctx, tenant.HeaderOrgID, "../bad")

	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(tenant.ResourceAttr, "acme")
	entityRecord(rl.ScopeLogs().AppendEmpty(), evEntityState, model.TypeHost, map[string]string{"host.id": "h-acme"}, nil)

	_, err = client.Export(ctx, plogotlp.NewExportRequestFromLogs(ld))
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("export error code = %v, want %v (err: %v)", status.Code(err), codes.InvalidArgument, err)
	}

	const exportDur = "toise_ingest_export_duration_seconds"
	if got := histCount(t, m, exportDur); got != 1 {
		t.Errorf("export_duration samples = %d, want 1 (the client delay runs even for a refused export)", got)
	}
}
