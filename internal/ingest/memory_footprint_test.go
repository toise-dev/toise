package ingest

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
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

// BenchmarkGraphMemoryFootprint measures how much live Go heap the in-memory
// graph retains per entity after ingesting a network-shaped fleet through the
// real OTLP ingest path at several scales. It is a measurement benchmark, not
// a regression guard, and is skipped unless explicitly enabled:
//
//	TOISE_FOOTPRINT=1 TOISE_FOOTPRINT_SCALES=1,10 go test ./internal/ingest -run '^$' -bench GraphMemoryFootprint -benchtime=1x
func BenchmarkGraphMemoryFootprint(b *testing.B) {
	if os.Getenv("TOISE_FOOTPRINT") == "" {
		b.Skip("set TOISE_FOOTPRINT=1 to run; heavy")
	}
	for _, scale := range parseFootprintScales(b) {
		b.Run(fmt.Sprintf("scale-%d", scale), func(b *testing.B) {
			benchFootprintScale(b, scale)
		})
	}
}

func parseFootprintScales(b *testing.B) []int {
	raw := os.Getenv("TOISE_FOOTPRINT_SCALES")
	if raw == "" {
		raw = "1,3,10"
	}
	parts := strings.Split(raw, ",")
	scales := make([]int, 0, len(parts))
	for _, part := range parts {
		n, convErr := strconv.Atoi(strings.TrimSpace(part))
		if convErr != nil || n <= 0 {
			b.Fatalf("invalid TOISE_FOOTPRINT_SCALES value %q", part)
		}
		scales = append(scales, n)
	}
	return scales
}

func benchFootprintScale(b *testing.B, scale int) {
	client, g, st := startFootprintReceiver(b)

	runtime.GC()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	sen := newFootprintSender(b, client, 2000)
	devSen := newFootprintSender(b, client, 5)
	start := time.Now()
	ingestFootprintFleet(sen, devSen, scale)
	sen.flush()
	devSen.flush()
	ingestDur := time.Since(start)

	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	writeFootprintHeapProfile(b, scale)
	ents := g.EntityCount()
	rels := g.RelationCount()
	runtime.KeepAlive(g)

	live := after.HeapAlloc - base.HeapAlloc
	if after.HeapAlloc < base.HeapAlloc {
		live = 0
	}

	b.ReportMetric(float64(ents), "entities")
	b.ReportMetric(float64(rels), "relations")
	b.ReportMetric(float64(live)/float64(ents), "heap-B/entity")
	b.ReportMetric(float64(live)/float64(ents+rels), "heap-B/object")
	b.ReportMetric(float64(live)/(1<<20), "heap-MiB")
	b.ReportMetric(float64(after.HeapInuse)/(1<<20), "inuse-MiB")
	b.ReportMetric(float64(st.DiskUsage())/(1<<20), "disk-MiB")
	b.ReportMetric(ingestDur.Seconds(), "ingest-s")

	b.Logf("scale=%d entities=%d relations=%d heap-B/entity=%.0f heap-B/object=%.0f heap-MiB=%.1f inuse-MiB=%.1f disk-MiB=%.1f ingest-s=%.1f",
		scale, ents, rels,
		float64(live)/float64(ents), float64(live)/float64(ents+rels),
		float64(live)/(1<<20), float64(after.HeapInuse)/(1<<20),
		float64(st.DiskUsage())/(1<<20), ingestDur.Seconds())
}

func startFootprintReceiver(b *testing.B) (plogotlp.GRPCClient, *projection.Graph, *store.Store) {
	st, openErr := store.Open(b.TempDir(), store.DefaultConfig())
	if openErr != nil {
		b.Fatalf("open store: %v", openErr)
	}
	b.Cleanup(func() { _ = st.Close() })
	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))
	rec := NewReceiver(eng, nil)
	lis, listenErr := net.Listen("tcp", "127.0.0.1:0")
	if listenErr != nil {
		b.Fatalf("listen: %v", listenErr)
	}
	go func() { _ = rec.Serve(lis) }()
	b.Cleanup(rec.Stop)
	conn, dialErr := grpc.NewClient(lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(64<<20)))
	if dialErr != nil {
		b.Fatalf("dial: %v", dialErr)
	}
	b.Cleanup(func() { _ = conn.Close() })
	return plogotlp.NewGRPCClient(conn), g, st
}

// footprintSender batches log records into exports of at most max records,
// flushing early when the scope changes so a single export never mixes
// families. The server's gRPC receive limit is 4 MiB, and callers keep each
// export comfortably under that by choosing max appropriately.
type footprintSender struct {
	b         *testing.B
	client    plogotlp.GRPCClient
	max       int
	lds       plog.Logs
	rl        plog.ResourceLogs
	sl        plog.ScopeLogs
	scopeName string
	count     int
}

func newFootprintSender(b *testing.B, client plogotlp.GRPCClient, max int) *footprintSender {
	return &footprintSender{b: b, client: client, max: max}
}

func (s *footprintSender) emit(scope string, fill func(plog.ScopeLogs)) {
	if s.count >= s.max || (s.count > 0 && s.scopeName != scope) {
		s.flush()
	}
	if s.count == 0 {
		s.lds = plog.NewLogs()
		s.rl = s.lds.ResourceLogs().AppendEmpty()
		s.rl.Resource().Attributes().PutStr(resAttrProducer, "footprint-agent")
		s.sl = s.rl.ScopeLogs().AppendEmpty()
		s.sl.Scope().SetName(scope)
		s.scopeName = scope
	}
	fill(s.sl)
	s.count++
}

func (s *footprintSender) flush() {
	if s.count == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	resp, exportErr := s.client.Export(ctx, plogotlp.NewExportRequestFromLogs(s.lds))
	cancel()
	if exportErr != nil {
		s.b.Fatalf("export: %v", exportErr)
	}
	if resp.PartialSuccess().RejectedLogRecords() != 0 {
		s.b.Fatalf("partial success: %s", resp.PartialSuccess().ErrorMessage())
	}
	s.lds = plog.NewLogs()
	s.count = 0
	s.scopeName = ""
}

func ingestFootprintFleet(sen, devSen *footprintSender, scale int) {
	devices := 24 * scale
	interfaces := 3280 * scale
	routes := 1214 * scale
	neighbors := 17874 * scale
	hosts := 12 * scale
	services := 644 * scale

	devID := func(d int) string { return fmt.Sprintf("dev-%05d", d) }
	ifaceID := func(d, idx int) map[string]string {
		return map[string]string{
			"network.device.id":       devID(d),
			"network.interface.index": strconv.Itoa(idx),
		}
	}
	routeID := func(d, r int) map[string]string {
		return map[string]string{
			"network.device.id": devID(d),
			"route.destination": fmt.Sprintf("10.%d.%d.%d/32", (r>>16)&0xff, (r>>8)&0xff, r&0xff),
			"next_hop.ip":       fmt.Sprintf("10.255.%d.1", r%250),
		}
	}
	// Interfaces are assigned round-robin over devices, so device d owns the
	// indices d, d+devices, d+2*devices, ...
	perDev := func(d int) int { return (interfaces - d + devices - 1) / devices }

	for h := 0; h < hosts; h++ {
		sen.emit("senhub-agent/otlp-entities", func(sl plog.ScopeLogs) {
			entityRecord(sl, evEntityState, model.TypeHost,
				map[string]string{"host.id": fmt.Sprintf("host-%05d", h)},
				map[string]string{
					"host.name": fmt.Sprintf("srv-%05d", h),
					"os.type":   "linux",
				})
		})
	}

	for k := 0; k < services; k++ {
		hostID := fmt.Sprintf("host-%05d", k%hosts)
		sen.emit("senhub-agent/otlp-entities", func(sl plog.ScopeLogs) {
			embeddedEntity(sl, t0, model.TypeHostService,
				map[string]string{"host.id": hostID, "host.service.name": fmt.Sprintf("svc-%05d", k)},
				[]relDesc{{relType: model.RelRunsOn, toType: model.TypeHost, toID: map[string]string{"host.id": hostID}}})
		})
	}

	for i := 0; i < interfaces; i++ {
		d := i % devices
		sen.emit("senhub-agent/snmp-ifmib", func(sl plog.ScopeLogs) {
			entityRecord(sl, evEntityState, model.TypeNetworkInterface, ifaceID(d, i), map[string]string{
				"network.interface.name":              fmt.Sprintf("GigabitEthernet1/0/%d", i),
				"network.interface.operational_state": "up",
				"network.interface.admin_state":       "up",
				"network.interface.mtu":               "1500",
				"network.interface.bandwidth":         "1000000000",
				"network.interface.physical_address":  ifaceMAC(i),
				"interface.type":                      "ethernetCsmacd",
			})
		})
	}

	for r := 0; r < routes; r++ {
		d := r % devices
		sen.emit("senhub-agent/snmp-route", func(sl plog.ScopeLogs) {
			entityRecord(sl, evEntityState, model.TypeNetworkRoute, routeID(d, r), map[string]string{
				"metric":                      "0",
				"route.protocol":              "static",
				"route.type":                  "remote",
				"network.interface.name":      "Vlan1",
				"network.route.protocol.code": "3",
			})
		})
	}

	sen.flush()
	// Devices carry one embedded relation per owned interface and route, so a
	// single record can be large; devSen keeps only a handful per export.
	for d := 0; d < devices; d++ {
		devSen.emit("senhub-agent/snmp-ifmib", func(sl plog.ScopeLogs) {
			rels := make([]relDesc, 0, perDev(d)+routes/devices+1)
			for m := 0; m < perDev(d); m++ {
				rels = append(rels, relDesc{
					relType: model.RelHasInterface,
					toType:  model.TypeNetworkInterface,
					toID:    ifaceID(d, d+m*devices),
				})
			}
			for r := d; r < routes; r += devices {
				rels = append(rels, relDesc{
					relType: model.RelHasRoute,
					toType:  model.TypeNetworkRoute,
					toID:    routeID(d, r),
				})
			}
			embeddedEntity(sl, t0, model.TypeNetworkDevice,
				map[string]string{"network.device.id": devID(d)}, rels)
		})
	}

	devSen.flush()
	for n := 0; n < neighbors; n++ {
		d := n % devices
		pd := perDev(d)
		k := n % pd
		rels := []relDesc{{
			relType: model.RelNeighborOf,
			toType:  model.TypeNetworkInterface,
			toID:    ifaceID(d, d+k*devices),
		}}
		if n%20 == 0 && pd > 1 {
			rels = append(rels, relDesc{
				relType: model.RelNeighborOf,
				toType:  model.TypeNetworkInterface,
				toID:    ifaceID(d, d+((k+1)%pd)*devices),
			})
		}
		sen.emit("senhub-agent/snmp-fdb", func(sl plog.ScopeLogs) {
			embeddedEntity(sl, t0, model.TypeNetworkNeighbor,
				map[string]string{"network.device.id": devID(d), "toise.mac": neighborMAC(n)}, rels)
		})
	}
}

func ifaceMAC(i int) string {
	return fmt.Sprintf("00:1b:21:%02x:%02x:%02x", (i>>16)&0xff, (i>>8)&0xff, i&0xff)
}

func neighborMAC(n int) string {
	return fmt.Sprintf("02:f0:0d:%02x:%02x:%02x", (n>>16)&0xff, (n>>8)&0xff, n&0xff)
}

// writeFootprintHeapProfile dumps the heap while the graph is still live,
// which a -memprofile written after the benchmark returns cannot show.
func writeFootprintHeapProfile(b *testing.B, scale int) {
	dir := os.Getenv("TOISE_FOOTPRINT_HEAPPROFILE")
	if dir == "" {
		return
	}
	f, createErr := os.Create(fmt.Sprintf("%s/heap-scale-%d.pprof", dir, scale))
	if createErr != nil {
		b.Fatalf("create heap profile: %v", createErr)
	}
	defer func() { _ = f.Close() }()
	if writeErr := pprof.Lookup("heap").WriteTo(f, 0); writeErr != nil {
		b.Fatalf("write heap profile: %v", writeErr)
	}
}
