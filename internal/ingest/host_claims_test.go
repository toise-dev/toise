package ingest

import (
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/tenant"
)

const claimsTenant = "tenant-a"

func startClaimsReceiver(t *testing.T) (plogotlp.GRPCClient, *Metrics, *Receiver) {
	t.Helper()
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
		t.Fatalf("net.Listen: %v", err)
	}
	go func() { _ = rec.Serve(lis) }()
	t.Cleanup(rec.Stop)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return plogotlp.NewGRPCClient(conn), m, rec
}

// exportHost sends one agent's own host, as an agent does: its producer,
// host.id and host.name on the resource, and the host entity it describes.
func exportHost(t *testing.T, client plogotlp.GRPCClient, producer, hostID, hostName string) {
	t.Helper()
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	attrs := rl.Resource().Attributes()
	attrs.PutStr(resAttrProducer, producer)
	attrs.PutStr("host.id", hostID)
	attrs.PutStr("host.name", hostName)
	attrs.PutStr(tenant.ResourceAttr, claimsTenant)
	sl := rl.ScopeLogs().AppendEmpty()
	entityRecord(sl, evEntityState, model.TypeHost, map[string]string{"host.id": hostID}, map[string]string{"host.name": hostName})
	export(t, client, ld)
}

func identityConflicts(t *testing.T, m *Metrics, reason string) float64 {
	t.Helper()
	return counter(t, readCounters(t, m), "toise_ingest_identity_conflicts_total", reason, claimsTenant)
}

// Two machines cloned with their firmware UUID, each with its own agent key and
// the same name: Toise holds a single host for both, and nothing but the
// second agent behind that host.id can tell.
func TestClonedHostIDIsFlagged(t *testing.T) {
	client, m, rec := startClaimsReceiver(t)

	exportHost(t, client, "agent-a", "0b6f2f8e-0000-4000-8000-000000000001", "web01")
	exportHost(t, client, "agent-a", "0b6f2f8e-0000-4000-8000-000000000001", "web01")
	if got := identityConflicts(t, m, conflictReasonSharedHostID); got != 0 {
		t.Fatalf("shared_host_id after one agent re-exporting = %v, want 0", got)
	}

	exportHost(t, client, "agent-b", "0b6f2f8e-0000-4000-8000-000000000001", "web01")
	if got := identityConflicts(t, m, conflictReasonSharedHostID); got < 1 {
		t.Fatalf("shared_host_id after a clone reported = %v, want >= 1", got)
	}
	if got := rec.HostClaimsFor(claimsTenant).AgentsOf("0b6f2f8e-0000-4000-8000-000000000001"); len(got) != 2 || got[0] != "agent-a" || got[1] != "agent-b" {
		t.Fatalf("AgentsOf = %v, want [agent-a agent-b]", got)
	}
}


func TestDistinctMachinesAreNotFlagged(t *testing.T) {
	client, m, _ := startClaimsReceiver(t)

	exportHost(t, client, "agent-a", "0b6f2f8e-0000-4000-8000-00000000000a", "web01.example.net")
	exportHost(t, client, "agent-b", "0b6f2f8e-0000-4000-8000-00000000000b", "web02.example.net")
	// An address is not a name: two machines reporting the same one (behind a
	// NAT, or before their name is set) are not one machine.
	exportHost(t, client, "agent-c", "0b6f2f8e-0000-4000-8000-00000000000c", "10.0.0.1")
	exportHost(t, client, "agent-d", "0b6f2f8e-0000-4000-8000-00000000000d", "10.0.0.1")
	for _, reason := range []string{conflictReasonSharedHostID} {
		if got := identityConflicts(t, m, reason); got != 0 {
			t.Fatalf("%s for distinct machines = %v, want 0", reason, got)
		}
	}
}

