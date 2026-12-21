package graphql_test

import (
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
	"github.com/toise-dev/toise/internal/store"
)

func newForgetfulStack(t *testing.T) (*client.Client, string, string) {
	t.Helper()

	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})

	processIdentity := []model.KeyValue{kv("pid", "100")}
	hostIdentity := []model.KeyValue{kv("host.id", "h1")}
	process := model.Entity{Type: model.TypeProcess, Identity: processIdentity}
	host := model.Entity{Type: model.TypeHost, Identity: hostIdentity}

	populatedGraph := projection.New()
	eng := change.New(populatedGraph, st, change.WithClock(func() time.Time { return t0 }))
	_, _ = eng.ObserveEntity(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  hostIdentity,
		EventTime: t0,
	})
	_, _ = eng.ObserveEntity(change.EntityObservation{
		Type:      model.TypeProcess,
		Identity:  processIdentity,
		EventTime: t0,
	})
	_, _, _ = eng.ObserveRelation(change.RelationObservation{
		Type: model.RelRunsOn,
		From: change.EndpointRef{
			Type:     model.TypeProcess,
			Identity: processIdentity,
		},
		To: change.EndpointRef{
			Type:     model.TypeHost,
			Identity: hostIdentity,
		},
		EventTime: t0,
	})

	res := &resolvers.Resolver{
		Graph:  projection.New(),
		Store:  st,
		Engine: eng,
		Now:    func() time.Time { return t0.Add(2 * time.Minute) },
	}
	c := client.New(graphql.NewHandler(res, graphql.Config{}))
	return c, process.IdentityHash(), host.IdentityHash()
}

func TestRecentChangesRelationFingerprintsUsePageEvents(t *testing.T) {
	c, processFingerprint, hostFingerprint := newForgetfulStack(t)

	const query = `
		query($from: String!, $to: String) {
			recentChanges(from: $from, to: $to) {
				edges {
					node {
						entity { identityFingerprint }
						relation { fromFingerprint toFingerprint }
					}
				}
			}
		}`

	var resp struct {
		RecentChanges struct {
			Edges []struct {
				Node struct {
					Entity *struct {
						IdentityFingerprint string `json:"identityFingerprint"`
					} `json:"entity"`
					Relation *struct {
						FromFingerprint string `json:"fromFingerprint"`
						ToFingerprint   string `json:"toFingerprint"`
					} `json:"relation"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"recentChanges"`
	}

	c.MustPost(query, &resp,
		client.Var("from", t0.Add(-time.Minute).Format(time.RFC3339)),
		client.Var("to", t0.Add(2*time.Minute).Format(time.RFC3339)),
	)

	entityFingerprints := make(map[string]bool)
	relationCount := 0
	for _, edge := range resp.RecentChanges.Edges {
		node := edge.Node
		if node.Entity != nil {
			entityFingerprints[node.Entity.IdentityFingerprint] = true
		}
		if node.Relation == nil {
			continue
		}
		relationCount++
		if node.Relation.FromFingerprint == "" {
			t.Error("relation fromFingerprint is empty")
		}
		if node.Relation.ToFingerprint == "" {
			t.Error("relation toFingerprint is empty")
		}
		if got := node.Relation.FromFingerprint; got != processFingerprint {
			t.Errorf("relation fromFingerprint = %q, want process fingerprint %q", got, processFingerprint)
		}
		if got := node.Relation.ToFingerprint; got != hostFingerprint {
			t.Errorf("relation toFingerprint = %q, want host fingerprint %q", got, hostFingerprint)
		}
	}

	if relationCount != 1 {
		t.Fatalf("relation count = %d, want 1", relationCount)
	}
	if !entityFingerprints[processFingerprint] {
		t.Errorf("process identityFingerprint %q is missing from the response entities", processFingerprint)
	}
	if !entityFingerprints[hostFingerprint] {
		t.Errorf("host identityFingerprint %q is missing from the response entities", hostFingerprint)
	}
}
