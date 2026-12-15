package ingest

import (
	"context"
	"fmt"
	"net"
	"strconv"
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
)

const (
	benchDevices        = 20
	benchPortsPerDevice = 200
	benchNeighbors      = 8000
)

func startBenchReceiver(b *testing.B) plogotlp.GRPCClient {
	b.Helper()
	st, err := store.Open(b.TempDir(), store.DefaultConfig())
	if err != nil {
		b.Fatalf("store: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })

	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))
	rec := NewReceiver(eng, nil)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatalf("listen: %v", err)
	}
	go func() { _ = rec.Serve(lis) }()
	b.Cleanup(rec.Stop)

	conn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(64<<20)),
	)
	if err != nil {
		b.Fatalf("dial: %v", err)
	}
	b.Cleanup(func() { _ = conn.Close() })
	return plogotlp.NewGRPCClient(conn)
}

func appendBenchInterfaces(ld plog.Logs) {
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(resAttrProducer, "bench-agent")
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("senhub-agent/snmp-ifmib")

	for d := 0; d < benchDevices; d++ {
		devID := fmt.Sprintf("dev-%02d", d)
		for p := 0; p < benchPortsPerDevice; p++ {
			entityRecord(
				sl,
				evEntityState,
				model.TypeNetworkInterface,
				map[string]string{
					"network.device.id":       devID,
					"network.interface.index": strconv.Itoa(p),
				},
				map[string]string{
					"network.interface.name": fmt.Sprintf("port%d", p),
					"oper_state":             "up",
				},
			)
		}
	}
}

func appendBenchNeighbors(ld plog.Logs, portOffset int) {
	rl := ld.ResourceLogs().AppendEmpty()
	rl.Resource().Attributes().PutStr(resAttrProducer, "bench-agent")
	sl := rl.ScopeLogs().AppendEmpty()
	sl.Scope().SetName("senhub-agent/snmp-fdb")

	for i := 0; i < benchNeighbors; i++ {
		devID := fmt.Sprintf("dev-%02d", i%benchDevices)
		mac := fmt.Sprintf("02-00-00-%02X-%02X-%02X", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
		portIdx := strconv.Itoa((i + portOffset) % benchPortsPerDevice)
		embeddedEntity(
			sl,
			t0,
			model.TypeNetworkNeighbor,
			map[string]string{
				"network.device.id": devID,
				"toise.mac":         mac,
			},
			[]relDesc{{
				relType: model.RelNeighborOf,
				toType:  model.TypeNetworkInterface,
				toID: map[string]string{
					"network.device.id":       devID,
					"network.interface.index": portIdx,
				},
			}},
		)
	}
}

// BenchmarkNetworkIngest measures end-to-end OTLP ingestion cost per record
// (gRPC, receiver, change engine, and fsynced store) on a realistic network
// batch to size server latency against OTLP client deadlines.
func BenchmarkNetworkIngest(b *testing.B) {
	client := startBenchReceiver(b)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// Seed the graph before timing so sub-benchmarks measure steady-state
	// heartbeats and relationship churn rather than initial cold inserts.
	seed := plog.NewLogs()
	appendBenchInterfaces(seed)
	appendBenchNeighbors(seed, 0)
	resp, err := client.Export(ctx, plogotlp.NewExportRequestFromLogs(seed))
	if err != nil {
		b.Fatalf("seed export: %v", err)
	}
	if n := resp.PartialSuccess().RejectedLogRecords(); n != 0 {
		b.Fatalf("seed export rejected %d records: %s", n, resp.PartialSuccess().ErrorMessage())
	}

	b.Run("ifmib-heartbeat-4000", func(b *testing.B) {
		const records = benchDevices * benchPortsPerDevice
		ld := plog.NewLogs()
		appendBenchInterfaces(ld)
		req := plogotlp.NewExportRequestFromLogs(ld)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := client.Export(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*records), "ns/record")
	})

	b.Run("fdb-heartbeat-8000", func(b *testing.B) {
		const records = benchNeighbors
		ld := plog.NewLogs()
		appendBenchNeighbors(ld, 0)
		req := plogotlp.NewExportRequestFromLogs(ld)

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := client.Export(ctx, req); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*records), "ns/record")
	})

	b.Run("fdb-move-8000", func(b *testing.B) {
		const records = benchNeighbors
		ld0 := plog.NewLogs()
		appendBenchNeighbors(ld0, 0)
		ld1 := plog.NewLogs()
		appendBenchNeighbors(ld1, 1)
		// Start with offset 1 so the first iteration also triggers a full move.
		reqs := [2]plogotlp.ExportRequest{
			plogotlp.NewExportRequestFromLogs(ld1),
			plogotlp.NewExportRequestFromLogs(ld0),
		}

		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := client.Export(ctx, reqs[i%2]); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*records), "ns/record")
	})
}
