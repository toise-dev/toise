package graphql_test

import (
	"testing"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

func TestEntityHostClaimCoverage(t *testing.T) {
	f := newHCFixture(t, hcAgents{"h-1": []string{"agent-b", "agent-a"}})
	id := f.observe(change.EntityObservation{
		Type:       model.TypeHost,
		Identity:   []model.KeyValue{kv("host.id", "h-1")},
		Attributes: []model.KeyValue{kv("host.name", "db02.example.net")},
		EventTime:  t0,
	})

	coverage := func() *string {
		t.Helper()
		var resp struct {
			Entity struct {
				HostClaim *struct {
					Coverage *string `json:"coverage"`
				} `json:"hostClaim"`
			} `json:"entity"`
		}
		f.client.MustPost(
			`query($id:ID!){ entity(id:$id){ hostClaim { coverage } } }`,
			&resp,
			client.Var("id", id),
		)
		if resp.Entity.HostClaim == nil {
			t.Fatal("hostClaim is null")
		}
		return resp.Entity.HostClaim.Coverage
	}

	if got := coverage(); got != nil {
		t.Fatalf("coverage on a fully attributed log = %q, want null", *got)
	}

	f.observe(change.EntityObservation{
		Type:      model.TypeServiceInstance,
		Identity:  []model.KeyValue{kv("service.instance.id", "agent-c")},
		EventTime: t0,
	})
	const want = "1 service instances wrote events with no producer: an absent producer proves nothing."
	if got := coverage(); got == nil || *got != want {
		t.Errorf("coverage = %v, want %q", got, want)
	}
}
