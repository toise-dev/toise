package graphql_test

import (
	"reflect"
	"strings"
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

type hcHostClaim struct {
	Message       string   `json:"message"`
	Producers     []string `json:"producers"`
	HostIDs       []string `json:"hostIds"`
	FormerHostIDs []string `json:"formerHostIds"`
}

type hcEntityResponse struct {
	Entity struct {
		HostClaim *hcHostClaim `json:"hostClaim"`
	} `json:"entity"`
}

type hcAgents map[string][]string

func (a hcAgents) AgentsOf(hostID string) []string {
	return a[hostID]
}

type hcFixture struct {
	client  *client.Client
	observe func(change.EntityObservation) string
}

func newHCFixture(t *testing.T, claims interface{ AgentsOf(string) []string }) hcFixture {
	t.Helper()

	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))

	observe := func(obs change.EntityObservation) string {
		t.Helper()
		event, err := eng.ObserveEntity(obs)
		if err != nil {
			t.Fatalf("ObserveEntity: %v", err)
		}
		return string(event.Entity.Entity.ID)
	}

	res := &resolvers.Resolver{
		Graph:      g,
		Store:      st,
		Engine:     eng,
		Now:        func() time.Time { return t0.Add(time.Minute) },
		HostClaims: claims,
	}

	return hcFixture{
		client:  client.New(graphql.NewHandler(res, graphql.Config{})),
		observe: observe,
	}
}

func queryHCHostClaim(c *client.Client, id string) hcEntityResponse {
	var resp hcEntityResponse
	c.MustPost(
		`query($id:ID!){ entity(id:$id){ hostClaim { message producers hostIds formerHostIds } } }`,
		&resp,
		client.Var("id", id),
	)
	return resp
}

func TestEntityHostClaim(t *testing.T) {
	t.Run("shared host name", func(t *testing.T) {
		f := newHCFixture(t, nil)
		firstID := f.observe(change.EntityObservation{
			Type:       model.TypeHost,
			Identity:   []model.KeyValue{kv("host.id", "h-2")},
			Attributes: []model.KeyValue{kv("host.name", "db01.example.net")},
			EventTime:  t0,
		})
		f.observe(change.EntityObservation{
			Type:       model.TypeHost,
			Identity:   []model.KeyValue{kv("host.id", "h-9")},
			Attributes: []model.KeyValue{kv("host.name", "db01.example.net")},
			EventTime:  t0,
		})

		claim := queryHCHostClaim(f.client, firstID).Entity.HostClaim
		if claim == nil {
			t.Fatal("hostClaim is null")
		}
		if want := []string{"h-2", "h-9"}; !reflect.DeepEqual(claim.HostIDs, want) {
			t.Errorf("hostIds = %v, want %v", claim.HostIDs, want)
		}
		if len(claim.Producers) != 0 {
			t.Errorf("producers = %v, want []", claim.Producers)
		}
		if claim.Message == "" {
			t.Error("message is empty")
		}
	})

	t.Run("several producers", func(t *testing.T) {
		f := newHCFixture(t, hcAgents{"h-1": []string{"agent-b", "agent-a"}})
		id := f.observe(change.EntityObservation{
			Type:       model.TypeHost,
			Identity:   []model.KeyValue{kv("host.id", "h-1")},
			Attributes: []model.KeyValue{kv("host.name", "db02.example.net")},
			EventTime:  t0,
		})

		claim := queryHCHostClaim(f.client, id).Entity.HostClaim
		if claim == nil {
			t.Fatal("hostClaim is null")
		}
		if want := []string{"agent-a", "agent-b"}; !reflect.DeepEqual(claim.Producers, want) {
			t.Errorf("producers = %v, want %v", claim.Producers, want)
		}
		if len(claim.HostIDs) != 0 {
			t.Errorf("hostIds = %v, want []", claim.HostIDs)
		}
		if !strings.Contains(claim.Message, "Several agents report this host.id") {
			t.Errorf("message = %q, want host.id producer explanation", claim.Message)
		}
	})

	t.Run("uncontested host", func(t *testing.T) {
		f := newHCFixture(t, nil)
		id := f.observe(change.EntityObservation{
			Type:       model.TypeHost,
			Identity:   []model.KeyValue{kv("host.id", "h-3")},
			Attributes: []model.KeyValue{kv("host.name", "db03.example.net")},
			EventTime:  t0,
		})

		if claim := queryHCHostClaim(f.client, id).Entity.HostClaim; claim != nil {
			t.Errorf("hostClaim = %+v, want null", claim)
		}
	})

	t.Run("non host entity", func(t *testing.T) {
		f := newHCFixture(t, nil)
		id := f.observe(change.EntityObservation{
			Type:      "app",
			Identity:  []model.KeyValue{kv("app.build_id", "b1")},
			EventTime: t0,
		})

		if claim := queryHCHostClaim(f.client, id).Entity.HostClaim; claim != nil {
			t.Errorf("hostClaim = %+v, want null", claim)
		}
	})
}
