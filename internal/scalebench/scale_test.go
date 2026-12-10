//go:build scale

package scalebench_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/groups"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/netdiff"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
	"github.com/toise-dev/toise/internal/traverse"
)

func envInts(key string, def []int) []int {
	raw := os.Getenv(key)
	if raw == "" {
		return def
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n <= 0 {
			continue
		}
		out = append(out, n)
	}
	return out
}

func envInt(key string, def int) int {
	if raw := os.Getenv(key); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// Sinks keep benchmark results alive so the compiler cannot elide the work.
var (
	sinkEntities  []model.Entity
	sinkRelations []model.Relation
	sinkSummary   groups.Summary
	sinkImpacted  []traverse.Impacted
	sinkResult    netdiff.Result
	sinkTotal     int
	sinkNext      string
)

func entEvent(ts time.Time, ct model.ChangeType, e model.Entity) model.Event {
	return model.Event{Entity: &model.EntityEvent{
		EventID: model.NewEventID(), ChangeType: ct, Entity: e,
		EventTime: ts, RecordedAt: ts, SchemaVersion: model.SchemaVersion,
	}}
}

func relEvent(ts time.Time, rel model.Relation) model.Event {
	return model.Event{Relation: &model.RelationEvent{
		EventID: model.NewEventID(), ChangeType: model.RelationAdded, Relation: rel,
		EventTime: ts, RecordedAt: ts, SchemaVersion: model.SchemaVersion,
	}}
}

func kv(k, v string) model.KeyValue { return model.KeyValue{Key: k, Value: model.StringValue(v)} }

// buildFleet synthesizes a deterministic fleet of n entities and applies it to g.
// Returns one host id and the listener on host 0 at port 8000.
func buildFleet(b *testing.B, g *projection.Graph, n int) (hostID, listenerID model.EntityID) {
	b.Helper()
	rnd := rand.New(rand.NewPCG(7, 7))
	ts := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	hosts := n / 120
	if hosts == 0 {
		b.Fatalf("size %d too small for a fleet (needs >= 120)", n)
	}
	apply := func(ev model.Event) { g.Apply(ev) }
	addrOf := func(i, k int) string {
		// Unique IPv4 in 10.0.0.0/8 derived deterministically from (i, k).
		v := uint32(i)*3 + uint32(k) + 1
		return fmt.Sprintf("10.%d.%d.%d", v>>16&0xff, v>>8&0xff, v&0xff)
	}
	endpointIDs := map[string]model.EntityID{}
	hostServicePerHost := 120 - (1 + 3 + 3 + 20 + 11 + 7) // fill remainder

	for i := 0; i < hosts; i++ {
		site := fmt.Sprintf("site%d", i%50)
		host := model.Entity{ID: model.NewEntityID(), Type: model.TypeHost,
			Identity:   []model.KeyValue{kv("host.id", fmt.Sprintf("h%d", i))},
			Attributes: []model.KeyValue{kv("senhub.location.site", site), kv("entity.owner.team", fmt.Sprintf("team%d", i%20))}}
		apply(entEvent(ts, model.EntityCreated, host))
		if i == 0 {
			hostID = host.ID
		}

		var ifaces []model.Entity
		for k := 0; k < 3; k++ {
			ifc := model.Entity{ID: model.NewEntityID(), Type: model.TypeNetworkInterface,
				Identity: []model.KeyValue{kv("host.id", fmt.Sprintf("h%d", i)), kv("network.interface.name", fmt.Sprintf("eth%d", k))}}
			apply(entEvent(ts, model.EntityCreated, ifc))
			apply(relEvent(ts, model.NewRelation(model.RelHasInterface, host.ID, ifc.ID)))
			ifaces = append(ifaces, ifc)

			addr := model.Entity{ID: model.NewEntityID(), Type: model.TypeNetworkAddress,
				Identity: []model.KeyValue{kv("network.address", addrOf(i, k))}}
			apply(entEvent(ts, model.EntityCreated, addr))
			apply(relEvent(ts, model.NewRelation(model.RelBoundTo, addr.ID, ifc.ID)))
		}

		for k := 0; k < 20; k++ {
			port := 8000 + k
			la := "0.0.0.0"
			if k%2 == 0 {
				la = addrOf(i, 0)
			}
			l := model.Entity{ID: model.NewEntityID(), Type: model.TypeServiceListener,
				Identity: []model.KeyValue{kv("service.endpoint", fmt.Sprintf("h%d:%d/tcp", i, port))},
				Attributes: []model.KeyValue{kv("listen.address", la), kv("server.port", strconv.Itoa(port)),
					kv("process.executable.name", fmt.Sprintf("svc%d", k%11))}}
			apply(entEvent(ts, model.EntityCreated, l))
			apply(relEvent(ts, model.NewRelation(model.RelRunsOn, l.ID, host.ID)))
			if i == 0 && port == 8000 {
				listenerID = l.ID
			}
		}

		var instances []model.Entity
		for k := 0; k < 11; k++ {
			inst := model.Entity{ID: model.NewEntityID(), Type: model.TypeServiceInstance,
				Identity:   []model.KeyValue{kv("service.instance.id", fmt.Sprintf("h%d-svc%d", i, k))},
				Attributes: []model.KeyValue{kv("service.name", fmt.Sprintf("svc%d", k)), kv("senhub.location.site", site)}}
			apply(entEvent(ts, model.EntityCreated, inst))
			apply(relEvent(ts, model.NewRelation(model.RelRunsOn, inst.ID, host.ID)))
			instances = append(instances, inst)
		}

		for k := 0; k < 7; k++ {
			var addr string
			port := "443"
			if k != 2 {
				addr = addrOf(rnd.IntN(hosts), 0)
				port = strconv.Itoa(8000 + rnd.IntN(20))
			} else {
				addr = fmt.Sprintf("203.0.113.%d", 1+i%254)
			}
			ep := model.Entity{Type: model.TypeNetworkEndpoint,
				Identity: []model.KeyValue{kv("server.address", addr), kv("server.port", port), kv("network.transport", "tcp")}}
			// Deduplicate by identity: reuse the id when the endpoint already exists.
			key := addr + ":" + port
			if id, ok := endpointIDs[key]; ok {
				ep.ID = id
			} else {
				ep.ID = model.NewEntityID()
				endpointIDs[key] = ep.ID
				apply(entEvent(ts, model.EntityCreated, ep))
			}
			apply(relEvent(ts, model.NewRelation(model.RelDependsOn, instances[k%11].ID, ep.ID)))
		}

		for k := 0; k < hostServicePerHost; k++ {
			hs := model.Entity{ID: model.NewEntityID(), Type: model.TypeHostService,
				Identity: []model.KeyValue{kv("host.id", fmt.Sprintf("h%d", i)), kv("host.service.name", fmt.Sprintf("unit%d", k))}}
			apply(entEvent(ts, model.EntityCreated, hs))
			apply(relEvent(ts, model.NewRelation(model.RelRunsOn, hs.ID, host.ID)))
		}
	}
	return hostID, listenerID
}

func summarize(g *projection.Graph, opt groups.Options) groups.Summary {
	return groups.Summarize(g.ListEntities(""), g.ListRelations("", "", ""), opt)
}

func BenchmarkScale(b *testing.B) {
	sizes := envInts("TOISE_SCALE_SIZES", []int{100000})
	impactMax := envInt("TOISE_SCALE_IMPACT_MAX", 100000)
	for _, size := range sizes {
		b.Run(fmt.Sprintf("n=%d", size), func(b *testing.B) {
			g := projection.New()
			start := time.Now()
			hostID, listenerID := buildFleet(b, g, size)
			build := time.Since(start)
			events := g.EntityCount() + g.RelationCount()
			b.Run("BuildAndHeap", func(b *testing.B) {
				b.Logf("built %d entities + %d relations in %v (%.0f Apply/s)",
					g.EntityCount(), g.RelationCount(), build, float64(events)/build.Seconds())

				runtime.GC()
				runtime.GC()
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				b.ReportMetric(float64(ms.HeapAlloc)/float64(g.EntityCount()), "bytes/entity")
				b.ReportMetric(float64(ms.HeapAlloc)/(1<<20), "MiB-total")
				b.Logf("heap: %.1f MiB, %.0f bytes/entity",
					float64(ms.HeapAlloc)/(1<<20), float64(ms.HeapAlloc)/float64(g.EntityCount()))
			})

			b.Run("GroupSummaryHostsBySite", func(b *testing.B) {
				b.ReportAllocs()
				opt := groups.Options{Key: "senhub.location.site", Include: map[string]struct{}{model.TypeHost: {}}}
				for i := 0; i < b.N; i++ {
					sinkSummary = summarize(g, opt)
				}
			})
			b.Run("GroupSummaryInheritAll", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sinkSummary = summarize(g, groups.Options{Key: "senhub.location.site", Inherit: true})
				}
			})
			b.Run("EntitiesFirstPage", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sinkEntities, sinkNext, sinkTotal = g.PageEntitiesExcept("", nil, "", 200)
				}
			})
			b.Run("HostsBySiteMatch", func(b *testing.B) {
				b.ReportAllocs()
				// Mirrors what the GraphQL resolver does for a match filter.
				want := map[string]string{"senhub.location.site": "site7"}
				for i := 0; i < b.N; i++ {
					var kept []model.Entity
					for _, e := range g.ListEntities(model.TypeHost) {
						if e.MatchAllAliased(want) {
							kept = append(kept, e)
							if len(kept) == 200 {
								break
							}
						}
					}
					sinkEntities = kept
				}
			})
			b.Run("RelationsFirstPage", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sinkRelations, sinkNext, sinkTotal = g.PageRelationsExcept("", "", "", nil, "", 200)
				}
			})
			b.Run("RelationsToHost", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sinkRelations, sinkNext, sinkTotal = g.PageRelationsExcept("", "", hostID, nil, "", 200)
				}
			})
			b.Run("NeighborsDepth2", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					sinkEntities = g.Neighbors(hostID, "", 2)
				}
			})
			if size <= impactMax {
				b.Run("Impact", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						sinkImpacted, _ = traverse.Impact(g, []model.EntityID{listenerID}, 3)
					}
				})
			} else {
				b.Logf("skipping Impact: size %d > TOISE_SCALE_IMPACT_MAX %d (quadratic today)", size, impactMax)
			}

			// One-shot measurement; run with -benchtime=1x.
			b.Run("IngestUnderRead", func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					if i > 0 {
						continue // repeated runs would re-apply and skew results
					}
					measureIngest(b, g, false)
					measureIngest(b, g, true)
				}
			})

			// Drop references before the next size so its heap numbers are clean.
			g = nil
			runtime.GC()
		})
	}
}

// measureIngest applies 100k fresh host.service events, optionally while a
// reader goroutine loops the site summary until the writer is done.
func measureIngest(b *testing.B, g *projection.Graph, concurrentRead bool) {
	const n = 100000
	tag := "alone"
	if concurrentRead {
		tag = "under-read"
	}
	evs := make([]model.Event, n)
	ts := time.Now().UTC()
	for k := 0; k < n; k++ {
		e := model.Entity{ID: model.NewEntityID(), Type: model.TypeHostService,
			Identity: []model.KeyValue{kv("host.id", fmt.Sprintf("ingest-host-%s", tag)), kv("host.service.name", fmt.Sprintf("unit%d", k))}}
		evs[k] = entEvent(ts, model.EntityCreated, e)
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	var readsCompleted int
	if concurrentRead {
		wg.Add(1)
		go func() {
			defer wg.Done()
			opt := groups.Options{Key: "senhub.location.site", Include: map[string]struct{}{model.TypeHost: {}}}
			for {
				select {
				case <-done:
					return
				default:
					sinkSummary = summarize(g, opt)
					readsCompleted++
				}
			}
		}()
	}
	var maxLat time.Duration
	start := time.Now()
	for _, ev := range evs {
		t0 := time.Now()
		g.Apply(ev)
		if d := time.Since(t0); d > maxLat {
			maxLat = d
		}
	}
	el := time.Since(start)
	close(done)
	wg.Wait()
	b.ReportMetric(float64(n)/el.Seconds(), tag+"-events/s")
	b.ReportMetric(float64(maxLat.Microseconds()), tag+"-max-apply-us")
	b.Logf("ingest %s: %.0f events/s, max Apply %v, reads completed: %d", tag, float64(n)/el.Seconds(), maxLat, readsCompleted)
}

func BenchmarkGraphDiff(b *testing.B) {
	sizes := envInts("TOISE_SCALE_DIFF_EVENTS", []int{100000})
	for _, w := range sizes {
		b.Run(fmt.Sprintf("w=%d", w), func(b *testing.B) {
			dir := b.TempDir()
			s, err := store.Open(dir, store.DefaultConfig())
			if err != nil {
				b.Fatalf("open store: %v", err)
			}
			defer func() {
				if err := s.Close(); err != nil {
					b.Fatalf("close store: %v", err)
				}
			}()

			base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
			window := time.Hour
			hosts := w / 50
			if hosts == 0 {
				b.Fatalf("window %d too small (needs >= 50)", w)
			}
			hostIDs := make([]string, hosts)
			hostEntityIDs := make([]model.EntityID, hosts)
			batch := make([]model.Event, 0, 1000)
			for i := 0; i < hosts; i++ {
				hostIDs[i] = fmt.Sprintf("dh%d", i)
				hostEntityIDs[i] = model.NewEntityID()
				e := model.Entity{ID: hostEntityIDs[i], Type: model.TypeHost,
					Identity: []model.KeyValue{kv("host.id", hostIDs[i])}}
				batch = append(batch, entEvent(base.Add(-time.Minute), model.EntityCreated, e))
			}
			if err := s.Append(batch...); err != nil {
				b.Fatalf("append hosts: %v", err)
			}
			batch = batch[:0]
			for i := 0; i < w; i++ {
				ct := model.EntityUnchanged
				if i%10 == 0 {
					ct = model.EntityAttributeUpdated
				}
				ts := base.Add(time.Duration(int64(i) * int64(window) / int64(w)))
				e := model.Entity{ID: hostEntityIDs[i%hosts], Type: model.TypeHost,
					Identity:   []model.KeyValue{kv("host.id", hostIDs[i%hosts])},
					Attributes: []model.KeyValue{kv("entity.owner.team", "team0")}}
				batch = append(batch, entEvent(ts, ct, e))
				if len(batch) == 1000 {
					if err := s.Append(batch...); err != nil {
						b.Fatalf("append: %v", err)
					}
					batch = batch[:0]
				}
			}
			if len(batch) > 0 {
				if err := s.Append(batch...); err != nil {
					b.Fatalf("append tail: %v", err)
				}
			}

			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				evs, err := netdiff.Collect(context.Background(), s, base, base.Add(window))
				if err != nil {
					b.Fatalf("collect: %v", err)
				}
				sinkResult = netdiff.Fold(evs, netdiff.Filter{}, 200)
				sinkTotal = len(evs)
				b.ReportMetric(float64(len(evs)), "events-in-window")
			}
		})
	}
}
