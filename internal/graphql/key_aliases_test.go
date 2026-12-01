package graphql_test

import (
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

func TestEntityAttributesRenderPublicKeyNames(t *testing.T) {
	s := newStack(t)
	ife, err := s.engine.ObserveEntity(change.EntityObservation{
		Type:       "network.interface",
		Identity:   []model.KeyValue{kv("host.id", "h1"), kv("if.index", "1")},
		Attributes: []model.KeyValue{kv("oper_state", "up")},
		EventTime:  t0,
	})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	c := s.client(t)
	var resp struct {
		Entity struct {
			Identity   []struct{ Key, Value string }
			Attributes []struct{ Key, Value string }
		}
	}
	c.MustPost(`query($id:ID!){ entity(id:$id){ identity{ key value } attributes{ key value } } }`, &resp,
		client.Var("id", string(ife.Entity.Entity.ID)))
	got := map[string]string{}
	for _, a := range resp.Entity.Attributes {
		got[a.Key] = a.Value
	}
	if got["network.interface.operational_state"] != "up" {
		t.Errorf("attributes = %v, want network.interface.operational_state=up", got)
	}
	if _, bad := got["oper_state"]; bad {
		t.Errorf("historic key leaked on GraphQL: %v", got)
	}
	var total struct{ Entities struct{ TotalCount int } }
	c.MustPost(`{ entities(filter:{type:"network.interface", match:[{key:"network.interface.operational_state", value:"up"}]}){ totalCount } }`, &total)
	if total.Entities.TotalCount != 1 {
		t.Errorf("filter on the new spelling: total = %d, want 1", total.Entities.TotalCount)
	}
}

func TestEntityTypeRendersPublicName(t *testing.T) {
	s := newStack(t)
	pod, err := s.engine.ObserveEntity(change.EntityObservation{
		Type: "pod", Identity: []model.KeyValue{kv("k8s.pod.uid", "p1")}, EventTime: t0,
	})
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	var resp struct{ Entity struct{ Type string } }
	s.client(t).MustPost(`query($id:ID!){ entity(id:$id){ type } }`, &resp, client.Var("id", string(pod.Entity.Entity.ID)))
	if resp.Entity.Type != "k8s.pod" {
		t.Errorf("type = %q, want k8s.pod", resp.Entity.Type)
	}
	var total struct{ Entities struct{ TotalCount int } }
	for _, typ := range []string{"pod", "k8s.pod"} {
		s.client(t).MustPost(`query($t:String){ entities(filter:{type:$t}){ totalCount } }`, &total, client.Var("t", typ))
		if total.Entities.TotalCount != 1 {
			t.Errorf("filter type %q: total = %d, want 1", typ, total.Entities.TotalCount)
		}
	}
}
