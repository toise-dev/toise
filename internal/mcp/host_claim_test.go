package mcp

import (
	"reflect"
	"testing"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

type fakeAgents map[string][]string

func (f fakeAgents) AgentsOf(hostID string) []string { return f[hostID] }

type claimingGraph struct {
	*fakeGraph
	claims projection.HostNameClaims
}

func (c claimingGraph) HostNameClaims() projection.HostNameClaims { return c.claims }

func claimHost(id, hostID, name string) model.Entity {
	return model.Entity{
		ID:       model.EntityID(id),
		Type:     model.TypeHost,
		Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(hostID)}},
		Attributes: []model.KeyValue{
			{Key: "host.name", Value: model.StringValue(name)},
		},
	}
}

func testClaims() projection.HostNameClaims {
	return projection.HostNameClaims{
		Shared:   map[string][]string{"db01": {"h-2", "h-9"}},
		Replaced: map[string][]string{"h-5": {"h-4"}},
	}
}

func TestGetEntityNamesHostClaims(t *testing.T) {
	g, st := newFixture()
	for _, e := range []model.Entity{
		claimHost("01HOST_CLONE", "h-1", "web01"),
		claimHost("01HOST_TWICE", "h-2", "db01.example.net"),
		claimHost("01HOST_CLEAN", "h-3", "app01"),
		claimHost("01HOST_RENEW", "h-5", "mail01"),
	} {
		g.entities[e.ID] = e
	}

	s := New(claimingGraph{g, testClaims()}, st)
	s.SetHostClaims(fakeAgents{"h-1": {"agent-b", "agent-a"}})

	get := func(id model.EntityID) *HostClaimOut {
		t.Helper()
		_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: string(id)})
		if err != nil {
			t.Fatalf("getEntity(%s): %v", id, err)
		}
		return out.HostClaim
	}

	if c := get("01HOST_CLONE"); c == nil {
		t.Fatal("cloned: HostClaim = nil")
	} else {
		if !reflect.DeepEqual(c.Producers, []string{"agent-a", "agent-b"}) {
			t.Errorf("cloned Producers = %v", c.Producers)
		}
		if c.HostIDs != nil {
			t.Errorf("cloned HostIDs = %v, want nil", c.HostIDs)
		}
		if c.FormerIDs != nil {
			t.Errorf("cloned FormerIDs = %v, want nil", c.FormerIDs)
		}
	}

	if c := get("01HOST_TWICE"); c == nil {
		t.Fatal("twice: HostClaim = nil")
	} else {
		if !reflect.DeepEqual(c.HostIDs, []string{"h-2", "h-9"}) {
			t.Errorf("twice HostIDs = %v", c.HostIDs)
		}
		if c.Producers != nil {
			t.Errorf("twice Producers = %v, want nil", c.Producers)
		}
	}

	if c := get("01HOST_RENEW"); c == nil {
		t.Fatal("renewed: HostClaim = nil")
	} else {
		if !reflect.DeepEqual(c.FormerIDs, []string{"h-4"}) {
			t.Errorf("renewed FormerIDs = %v", c.FormerIDs)
		}
		if c.HostIDs != nil || c.Producers != nil {
			t.Errorf("renewed HostIDs/Producers = %v/%v, want nil", c.HostIDs, c.Producers)
		}
	}

	if c := get("01HOST_CLEAN"); c != nil {
		t.Errorf("clean HostClaim = %+v, want nil", c)
	}
}

func TestHostClaimWithoutReceiverStillReadsNames(t *testing.T) {
	g, st := newFixture()
	for _, e := range []model.Entity{
		claimHost("01HOST_CLONE", "h-1", "web01"),
		claimHost("01HOST_TWICE", "h-2", "db01.example.net"),
	} {
		g.entities[e.ID] = e
	}

	s := New(claimingGraph{g, testClaims()}, st)

	_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: "01HOST_TWICE"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if out.HostClaim == nil {
		t.Fatal("twice: HostClaim = nil")
	}
	if !reflect.DeepEqual(out.HostClaim.HostIDs, []string{"h-2", "h-9"}) {
		t.Errorf("twice HostIDs = %v", out.HostClaim.HostIDs)
	}

	_, out, err = s.getEntity(t.Context(), nil, GetEntityInput{EntityID: "01HOST_CLONE"})
	if err != nil {
		t.Fatalf("getEntity: %v", err)
	}
	if out.HostClaim != nil {
		t.Errorf("cloned HostClaim = %+v, want nil", out.HostClaim)
	}
}

type producerClaimGraph struct {
	claimingGraph
	producerClaims projection.ProducerHostClaims
}

func (g producerClaimGraph) ProducerHostClaims() projection.ProducerHostClaims {
	return g.producerClaims
}

func TestProducerCoverageNote(t *testing.T) {
	tests := []struct {
		name   string
		claims projection.ProducerHostClaims
		want   string
	}{
		{
			name:   "complete attributed log",
			claims: projection.ProducerHostClaims{Complete: true},
			want:   "",
		},
		{
			name:   "incomplete log",
			claims: projection.ProducerHostClaims{Complete: false},
			want:   "the log does not cover the full 30-minute window: an absent producer proves nothing.",
		},
		{
			name: "events without producer",
			claims: projection.ProducerHostClaims{
				Complete:     true,
				Unattributed: 3,
			},
			want: "3 service instances wrote events with no producer: an absent producer proves nothing.",
		},
		{
			name: "truncated log",
			claims: projection.ProducerHostClaims{
				Complete:  true,
				Truncated: true,
			},
			want: "more producers spoke than are tracked: an absent producer proves nothing.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := producerCoverageNote(tt.claims); got != tt.want {
				t.Fatalf("producerCoverageNote() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetEntityAddsProducerCoverageToHostClaim(t *testing.T) {
	base, st := newFixture()
	claims := projection.ProducerHostClaims{
		Complete:     true,
		Unattributed: 2,
	}
	graph := producerClaimGraph{
		claimingGraph:  claimingGraph{fakeGraph: base},
		producerClaims: claims,
	}
	host := claimHost("01HOST_CLONE", "h-1", "web01")
	base.entities[host.ID] = host
	server := New(graph, st).SetHostClaims(fakeAgents{
		"h-1": {"p-a", "p-b"},
	})

	out := server.hostClaimFor(host, "")
	if out == nil {
		t.Fatal("hostClaimFor() returned nil for a cloned host")
	}
	if out.Coverage == "" {
		t.Fatal("hostClaimFor() returned an empty coverage note")
	}
	if want := producerCoverageNote(claims); out.Coverage != want {
		t.Fatalf("Coverage = %q, want %q", out.Coverage, want)
	}
}
