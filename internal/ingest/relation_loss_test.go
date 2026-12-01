package ingest

import (
	"context"
	"net"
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

type relCase struct {
	name             string
	fromType, toType string
	fromID, toID     map[string]string
	relType          string
}

func (c relCase) send(t *testing.T, targetFirst bool) (relations int) {
	t.Helper()
	client, g := startBufferedReceiver(t)
	ld := plog.NewLogs()
	sl := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
	if targetFirst {
		entityRecord(sl, evEntityState, c.toType, c.toID, nil)
	}
	embeddedEntity(sl, t0, c.fromType, c.fromID, []relDesc{{relType: c.relType, toType: c.toType, toID: c.toID}})
	if !targetFirst {
		entityRecord(sl, evEntityState, c.toType, c.toID, nil)
	}
	export(t, client, ld)
	return g.RelationCount()
}

func TestAnAcceptedRelationIsStoredOrRefused(t *testing.T) {
	cases := []relCase{
		{"part_of instance to service (nominal)", "service.instance", "service",
			map[string]string{"service.instance.id": "i1"}, map[string]string{"service.name": "svc"}, model.RelPartOf},
		{"scheduled_on pod to node, pod type", "pod", "k8s.node",
			map[string]string{"k8s.pod.uid": "p1"}, map[string]string{"k8s.node.uid": "n1"}, model.RelScheduledOn},
		{"scheduled_on pod to node, k8s.pod type", "k8s.pod", "k8s.node",
			map[string]string{"k8s.pod.uid": "p1"}, map[string]string{"k8s.node.uid": "n1"}, model.RelScheduledOn},
		{"runs_on service.instance to process", "service.instance", "process",
			map[string]string{"service.instance.id": "i1"}, map[string]string{"process.pid": "100"}, model.RelRunsOn},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, targetFirst := range []bool{true, false} {
				if rels := c.send(t, targetFirst); rels != 1 {
					t.Errorf("target first=%v: %d relations stored, want 1 (an accepted relation is stored, or the record is refused with a reason)", targetFirst, rels)
				}
			}
		})
	}
}

func exportResp(t *testing.T, c plogotlp.GRPCClient, ld plog.Logs) plogotlp.ExportResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := c.Export(ctx, plogotlp.NewExportRequestFromLogs(ld))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	return resp
}

func startBufferedReceiver(t *testing.T) (plogotlp.GRPCClient, *projection.Graph) {
	t.Helper()
	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }), change.WithRelationBuffer(30*time.Second))
	rec := NewReceiver(eng, nil)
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
	return plogotlp.NewGRPCClient(conn), g
}

func TestIngestRefusesAKnownTypeWithTheWrongIdentityKeys(t *testing.T) {
	client, g, _ := startReceiver(t)
	ld := plog.NewLogs()
	entityRecord(ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty(), evEntityState, "service",
		map[string]string{"service.id": "svc"}, nil)
	resp := exportResp(t, client, ld)
	if resp.PartialSuccess().RejectedLogRecords() != 1 || g.EntityCount() != 0 {
		t.Errorf("service {service.id}: rejected=%d entities=%d, want 1 rejected and nothing stored",
			resp.PartialSuccess().RejectedLogRecords(), g.EntityCount())
	}
	if msg := resp.PartialSuccess().ErrorMessage(); !strings.Contains(msg, "service.name") {
		t.Errorf("reason = %q, want it to name the expected key service.name", msg)
	}
}

func TestRelationEndpointTypesAreEnforcedForPartOfAndScheduledOn(t *testing.T) {
	cases := []struct {
		name string
		c    relCase
		want string
	}{
		{"part_of host to service", relCase{fromType: "host", toType: "service",
			fromID: map[string]string{"host.id": "h1"}, toID: map[string]string{"service.name": "svc"}, relType: model.RelPartOf}, "service.instance"},
		{"scheduled_on pod to host", relCase{fromType: "pod", toType: "host",
			fromID: map[string]string{"k8s.pod.uid": "p1"}, toID: map[string]string{"host.id": "h1"}, relType: model.RelScheduledOn}, "k8s.node"},
		{"scheduled_on k8s.pod to host", relCase{fromType: "k8s.pod", toType: "host",
			fromID: map[string]string{"k8s.pod.uid": "p1"}, toID: map[string]string{"host.id": "h1"}, relType: model.RelScheduledOn}, "k8s.node"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, g := startBufferedReceiver(t)
			ld := plog.NewLogs()
			sl := ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty()
			entityRecord(sl, evEntityState, tc.c.toType, tc.c.toID, nil)
			embeddedEntity(sl, t0, tc.c.fromType, tc.c.fromID, []relDesc{{relType: tc.c.relType, toType: tc.c.toType, toID: tc.c.toID}})
			ps := exportResp(t, client, ld).PartialSuccess()
			if ps.RejectedLogRecords() == 0 || !strings.Contains(ps.ErrorMessage(), tc.want) {
				t.Errorf("rejected=%d message=%q, want a refusal naming %s", ps.RejectedLogRecords(), ps.ErrorMessage(), tc.want)
			}
			if g.RelationCount() != 0 {
				t.Errorf("%d relations stored, want none", g.RelationCount())
			}
		})
	}
}

func TestTypesWithoutAConventionIdentityAreRefusedWithTheReason(t *testing.T) {
	for _, typ := range []string{"aws.eks", "browser", "cloud", "device", "faas", "heroku", "otel.scope"} {
		client, _, _ := startReceiver(t)
		ld := plog.NewLogs()
		entityRecord(ld.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty(), evEntityState, typ, map[string]string{"x.id": "1"}, nil)
		ps := exportResp(t, client, ld).PartialSuccess()
		if ps.RejectedLogRecords() != 1 || !strings.Contains(ps.ErrorMessage(), "no identity") {
			t.Errorf("%s: rejected=%d message=%q, want a reason saying the conventions define no identity", typ, ps.RejectedLogRecords(), ps.ErrorMessage())
		}
	}
}
