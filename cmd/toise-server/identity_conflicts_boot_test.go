package main

import (
	"log/slog"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"github.com/toise-dev/toise/internal/config"
	"github.com/toise-dev/toise/internal/store"
)

func exportFromAgent(t *testing.T, otlpAddr, agent, hostID, name string) {
	t.Helper()
	conn, err := grpc.NewClient(otlpAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	defer func() { _ = conn.Close() }()
	ld := plog.NewLogs()
	rl := ld.ResourceLogs().AppendEmpty()
	ra := rl.Resource().Attributes()
	ra.PutStr("service.instance.id", agent)
	ra.PutStr("host.id", hostID)
	ra.PutStr("host.name", name)
	lr := rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	lr.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	lr.SetEventName("entity.state")
	a := lr.Attributes()
	a.PutStr("entity.type", "host")
	a.PutEmptyMap("entity.id").PutStr("host.id", hostID)
	a.PutEmptyMap("entity.description").PutStr("host.name", name)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+bootToken)
	if _, err := plogotlp.NewGRPCClient(conn).Export(ctx, plogotlp.NewExportRequestFromLogs(ld)); err != nil {
		t.Fatalf("export: %v", err)
	}
}

// Two agents behind one host.id: the gauge the quality indicator reads must
// be published by the server, not only computed by the receiver.
func TestIdentityConflictsReachMetrics(t *testing.T) {
	httpAddr, otlpAddr := freeAddr(t), freeAddr(t)
	cfg, err := config.Load([]string{"--listen", httpAddr, "--otlp-listen", otlpAddr, "--data-dir", t.TempDir()}, func(k string) string {
		if k == "TOISE_AUTH_TOKENS" {
			return bootToken
		}
		return ""
	})
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- run(cfg, store.DefaultConfig(), slog.New(slog.DiscardHandler)) }()
	base := "http://" + httpAddr
	waitReady(t, base+"/readyz")
	defer func() {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Errorf("kill: %v", err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run returned error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("server did not stop within 10s")
		}
	}()

	exportFromAgent(t, otlpAddr, "agent-a", "0b6f2f8e-0000-4000-8000-0000000000d1", "web01")
	exportFromAgent(t, otlpAddr, "agent-b", "0b6f2f8e-0000-4000-8000-0000000000d1", "web01")
	want := `toise_identity_conflicts{reason="shared_host_id",tenant="default"} 1`
	deadline := time.Now().Add(5 * time.Second)
	for {
		body := authBody(t, base+"/metrics", bootToken)
		if strings.Contains(body, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("metric %q not found within 5s", want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
