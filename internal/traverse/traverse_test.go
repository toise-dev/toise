package traverse

import (
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func sv(s string) model.Value { return model.StringValue(s) }

func testGraph(t *testing.T) *projection.Graph {
	t.Helper()
	g := projection.New()
	ent := func(id, typ string, ident []model.KeyValue, attrs ...model.KeyValue) {
		g.Apply(model.Event{Entity: &model.EntityEvent{
			EventID: id + "-ev", ChangeType: model.EntityCreated,
			Entity: model.Entity{ID: model.EntityID(id), Type: typ, Identity: ident, Attributes: attrs},
		}})
	}
	rel := func(id, typ, from, to string) {
		g.Apply(model.Event{Relation: &model.RelationEvent{
			EventID: id + "-ev", ChangeType: model.RelationAdded,
			Relation: model.Relation{ID: model.RelationID(id), Type: typ,
				From: model.EntityID(from), To: model.EntityID(to)},
		}})
	}

	ent("svcA", model.TypeServiceInstance, []model.KeyValue{{Key: "service.instance.id", Value: sv("aaaa")}})
	ent("ep1", model.TypeNetworkEndpoint, []model.KeyValue{
		{Key: "server.address", Value: sv("10.0.0.5")},
		{Key: "server.port", Value: sv("443")},
		{Key: "network.transport", Value: sv("tcp")},
	})
	ent("hb", model.TypeHost, []model.KeyValue{{Key: "host.id", Value: sv("hb-uuid")}})
	ent("lisB", model.TypeServiceListener,
		[]model.KeyValue{{Key: "service.endpoint", Value: sv("hb-uuid:443/tcp")}},
		model.KeyValue{Key: "listen.address", Value: sv("0.0.0.0")})
	ent("ifB", model.TypeNetworkInterface, []model.KeyValue{{Key: "interface.name", Value: sv("eth0")}})
	ent("addrB", model.TypeNetworkAddress, []model.KeyValue{{Key: "network.address", Value: sv("10.0.0.5")}})
	ent("proc", model.TypeServiceInstance, []model.KeyValue{{Key: "service.instance.id", Value: sv("pppp")}})

	rel("d1", model.RelDependsOn, "svcA", "ep1")
	rel("r1", model.RelRunsOn, "lisB", "hb")
	rel("r2", model.RelHasInterface, "hb", "ifB")
	rel("r3", model.RelBoundTo, "addrB", "ifB")
	rel("r4", model.RelRunsOn, "proc", "hb")
	return g
}

func byID(impacted []Impacted) map[model.EntityID]Impacted {
	m := make(map[model.EntityID]Impacted, len(impacted))
	for _, i := range impacted {
		m[i.Entity.ID] = i
	}
	return m
}

func TestImpactFollowsRunsOnToDependents(t *testing.T) {
	g := testGraph(t)
	impacted, counts := Impact(g, []model.EntityID{"hb"}, 10)
	got := byID(impacted)

	proc, ok := got["proc"]
	if !ok || proc.Depth != 1 || proc.Via != model.RelRunsOn {
		t.Fatalf("proc = %+v (found %v), want depth 1 via runs_on", proc, ok)
	}
	if _, ok := got["hb"]; ok {
		t.Fatal("the seed must not be listed as impacted")
	}
	if counts[model.TypeServiceInstance] == 0 {
		t.Fatalf("counts = %v, want service.instance counted", counts)
	}
}

func TestImpactBridgesEndpointToListener(t *testing.T) {
	g := testGraph(t)
	impacted, _ := Impact(g, []model.EntityID{"lisB"}, 10)
	got := byID(impacted)

	ep, ok := got["ep1"]
	if !ok || ep.Depth != 1 || ep.Via != ViaResolvedEndpoint {
		t.Fatalf("ep1 = %+v (found %v), want depth 1 via %s", ep, ok, ViaResolvedEndpoint)
	}
	svc, ok := got["svcA"]
	if !ok || svc.Depth != 2 || svc.Via != model.RelDependsOn {
		t.Fatalf("svcA = %+v (found %v), want depth 2 via depends_on", svc, ok)
	}
}

func TestImpactHonorsDepth(t *testing.T) {
	g := testGraph(t)
	impacted, _ := Impact(g, []model.EntityID{"lisB"}, 1)
	if _, ok := byID(impacted)["svcA"]; ok {
		t.Fatal("svcA is two hops away and must not appear at depth 1")
	}
}
