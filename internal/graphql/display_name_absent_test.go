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

type dnaEntityResponse struct {
	Entity struct {
		Type                    string  `json:"type"`
		DisplayName             string  `json:"displayName"`
		DisplayNameAbsentReason *string `json:"displayNameAbsentReason"`
	} `json:"entity"`
}

func dnaQueryEntity(c *client.Client, id string) dnaEntityResponse {
	var resp dnaEntityResponse
	c.MustPost(
		`query($id:ID!){ entity(id:$id){ type displayName displayNameAbsentReason } }`,
		&resp,
		client.Var("id", id),
	)
	return resp
}

func TestEntityDisplayNameAbsentReason(t *testing.T) {
	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))

	appEvent, err := eng.ObserveEntity(change.EntityObservation{
		Type:      "app",
		Identity:  []model.KeyValue{kv("app.build_id", "b1")},
		EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity(app): %v", err)
	}
	hostEvent, err := eng.ObserveEntity(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h1")},
		EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity(host): %v", err)
	}

	res := &resolvers.Resolver{
		Graph:  g,
		Store:  st,
		Engine: eng,
		Now:    func() time.Time { return t0.Add(time.Minute) },
	}
	c := client.New(graphql.NewHandler(res, graphql.Config{}))

	reason, declared := model.DisplayNameAbsentReason("app")
	if !declared {
		t.Fatal("DisplayNameAbsentReason(app) is not declared")
	}
	appResp := dnaQueryEntity(c, string(appEvent.Entity.Entity.ID))
	if appResp.Entity.DisplayNameAbsentReason == nil {
		t.Fatal("app displayNameAbsentReason is null, want the declared reason")
	}
	if got := *appResp.Entity.DisplayNameAbsentReason; got != reason {
		t.Errorf("app displayNameAbsentReason = %q, want %q", got, reason)
	}

	hostResp := dnaQueryEntity(c, string(hostEvent.Entity.Entity.ID))
	if hostResp.Entity.DisplayNameAbsentReason != nil {
		t.Errorf(
			"host displayNameAbsentReason = %q, want null",
			*hostResp.Entity.DisplayNameAbsentReason,
		)
	}
}
