package mcp

import (
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

type fakeHostClaims struct{ agents, ids, former map[string][]string }

func (f fakeHostClaims) AgentsOf(hostID string) []string         { return f.agents[hostID] }
func (f fakeHostClaims) HostIDsNamed(name string) []string       { return f.ids[name] }
func (f fakeHostClaims) FormerHostIDsOf(name, hostID string) []string {
	return f.former[name+"/"+hostID]
}

func claimHost(id, hostID, name string) model.Entity {
	return model.Entity{ID: model.EntityID(id), Type: model.TypeHost,
		Identity:   []model.KeyValue{{Key: "host.id", Value: model.StringValue(hostID)}},
		Attributes: []model.KeyValue{{Key: "host.name", Value: model.StringValue(name)}}}
}

func TestGetEntityNamesHostClaims(t *testing.T) {
	g, st := newFixture()
	cloned := claimHost("01HOST_CLONE", "h-1", "web01")
	twice := claimHost("01HOST_TWICE", "h-2", "db01")
	clean := claimHost("01HOST_CLEAN", "h-3", "app01")
	renewed := claimHost("01HOST_RENEW", "h-5", "mail01")
	for _, e := range []model.Entity{cloned, twice, clean, renewed} {
		g.entities[e.ID] = e
	}
	s := New(g, st).SetHostClaims(fakeHostClaims{
		agents: map[string][]string{"h-1": {"agent-b", "agent-a"}},
		ids:    map[string][]string{"db01": {"h-9", "h-2"}},
		former: map[string][]string{"mail01/h-5": {"h-4"}},
	})

	get := func(id model.EntityID) *HostClaimOut {
		t.Helper()
		_, out, err := s.getEntity(t.Context(), nil, GetEntityInput{EntityID: string(id)})
		if err != nil {
			t.Fatalf("getEntity(%s): %v", id, err)
		}
		return out.HostClaim
	}
	if c := get(cloned.ID); c == nil || len(c.Producers) != 2 || c.Producers[0] != "agent-a" || c.HostIDs != nil {
		t.Fatalf("cloned host claim = %+v, want producers [agent-a agent-b] and no host ids", c)
	}
	if c := get(twice.ID); c == nil || len(c.HostIDs) != 2 || c.HostIDs[0] != "h-2" || c.Producers != nil {
		t.Fatalf("twice-named host claim = %+v, want host ids [h-2 h-9] and no producers", c)
	}
	if c := get(renewed.ID); c == nil || len(c.FormerIDs) != 1 || c.FormerIDs[0] != "h-4" || c.HostIDs != nil || c.Producers != nil {
		t.Fatalf("renewed host claim = %+v, want former host ids [h-4] only", c)
	}
	if c := get(clean.ID); c != nil {
		t.Fatalf("clean host claim = %+v, want nil", c)
	}
}
