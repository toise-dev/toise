package graphql_test

import (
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
	"github.com/toise-dev/toise/internal/telemetrykeys"
)

type telemetryKeysQueryKey struct {
	Key         string  `json:"key"`
	Value       string  `json:"value"`
	MetricLabel string  `json:"metricLabel"`
	Source      string  `json:"source"`
	Note        *string `json:"note"`
}

type telemetryKeysQueryPayload struct {
	Keys     []telemetryKeysQueryKey `json:"keys"`
	Guidance string                  `json:"guidance"`
}

type telemetryKeysQueryResponse struct {
	Entity *struct {
		TelemetryKeys *telemetryKeysQueryPayload `json:"telemetryKeys"`
	} `json:"entity"`
}

func queryEntityTelemetryKeys(t *testing.T, c *client.Client, id model.EntityID) telemetryKeysQueryPayload {
	t.Helper()

	var resp telemetryKeysQueryResponse
	c.MustPost(
		`query($id:ID!){ entity(id:$id){ telemetryKeys { keys { key value metricLabel source note } guidance } } }`,
		&resp,
		client.Var("id", string(id)),
	)
	if resp.Entity == nil {
		t.Fatal("entity is null")
	}
	if resp.Entity.TelemetryKeys == nil {
		t.Fatal("telemetryKeys is null")
	}
	return *resp.Entity.TelemetryKeys
}

func TestEntityTelemetryKeys(t *testing.T) {
	st, err := store.Open(t.TempDir(), store.DefaultConfig())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	g := projection.New()
	eng := change.New(g, st, change.WithClock(func() time.Time { return t0 }))

	hostEvent, err := eng.ObserveEntity(change.EntityObservation{
		Type:       model.TypeHost,
		Identity:   []model.KeyValue{kv("host.id", "h1")},
		Attributes: []model.KeyValue{kv("host.name", "web01")},
		EventTime:  t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity(host): %v", err)
	}
	listenerEvent, err := eng.ObserveEntity(change.EntityObservation{
		Type:       "service.listener",
		Identity:   []model.KeyValue{kv("service.endpoint", "h1:80/tcp")},
		Attributes: []model.KeyValue{kv("service.name", "tcp")},
		EventTime:  t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity(listener): %v", err)
	}
	_, _, err = eng.ObserveRelation(change.RelationObservation{
		Type:      model.RelRunsOn,
		From:      change.EndpointRef{Type: "service.listener", Identity: []model.KeyValue{kv("service.endpoint", "h1:80/tcp")}},
		To:        change.EndpointRef{Type: model.TypeHost, Identity: []model.KeyValue{kv("host.id", "h1")}},
		EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveRelation(runs_on): %v", err)
	}
	appEvent, err := eng.ObserveEntity(change.EntityObservation{
		Type:      "app",
		Identity:  []model.KeyValue{kv("app.build_id", "b1")},
		EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity(app): %v", err)
	}

	res := &resolvers.Resolver{
		Graph:  g,
		Store:  st,
		Engine: eng,
		Now:    func() time.Time { return t0.Add(time.Minute) },
	}
	c := client.New(graphql.NewHandler(res, graphql.Config{}))

	hostID := hostEvent.Entity.Entity.ID
	listenerID := listenerEvent.Entity.Entity.ID
	appID := appEvent.Entity.Entity.ID

	host := queryEntityTelemetryKeys(t, c, hostID)
	listener := queryEntityTelemetryKeys(t, c, listenerID)
	app := queryEntityTelemetryKeys(t, c, appID)

	t.Run("host", func(t *testing.T) {
		if len(host.Keys) != 2 {
			t.Fatalf("host keys = %+v, want host.id and host.name", host.Keys)
		}
		byKey := make(map[string]telemetryKeysQueryKey, len(host.Keys))
		for _, key := range host.Keys {
			byKey[key.Key] = key
		}
		idKey, ok := byKey["host.id"]
		if !ok || idKey.Value != "h1" || idKey.MetricLabel != "host_id" || idKey.Source != "identity" {
			t.Errorf("host.id key = %+v, want value h1, metricLabel host_id, source identity", idKey)
		}
		nameKey, ok := byKey["host.name"]
		if !ok {
			t.Fatal("host.name key is absent")
		}
		if nameKey.Value != "web01" || nameKey.MetricLabel != "host_name" || nameKey.Source != "attribute" {
			t.Errorf("host.name key = %+v, want value web01, metricLabel host_name, source attribute", nameKey)
		}
		const wantNote = "a name, not an identity: prefer host.id when both are present"
		if nameKey.Note == nil || *nameKey.Note != wantNote {
			t.Errorf("host.name note = %v, want %q", nameKey.Note, wantNote)
		}
		if host.Guidance == "" {
			t.Error("host guidance is empty")
		}
	})

	t.Run("listener", func(t *testing.T) {
		var inherited *telemetryKeysQueryKey
		for i := range listener.Keys {
			key := &listener.Keys[i]
			if key.Key == "service.endpoint" {
				t.Errorf("service.endpoint was offered without an incoming monitors edge: %+v", *key)
			}
			if key.Key == "host.id" {
				inherited = key
			}
		}
		if inherited == nil {
			t.Fatalf("listener keys = %+v, want inherited host.id", listener.Keys)
		}
		if inherited.Value != "h1" || !strings.Contains(inherited.Source, "via runs_on") {
			t.Errorf("inherited host.id = %+v, want value h1 and source containing via runs_on", *inherited)
		}
		if listener.Guidance == "" {
			t.Error("listener guidance is empty")
		}
	})

	t.Run("empty", func(t *testing.T) {
		if app.Keys == nil {
			t.Fatal("app keys is null, want a non-null empty list")
		}
		if len(app.Keys) != 0 {
			t.Errorf("app keys = %+v, want empty", app.Keys)
		}
		if !strings.HasPrefix(app.Guidance, "No telemetry join key") {
			t.Errorf("app guidance = %q, want prefix %q", app.Guidance, "No telemetry join key")
		}
	})

	t.Run("parity", func(t *testing.T) {
		ent, ok, deleted := g.GetEntity(hostID)
		if !ok || deleted {
			t.Fatalf("GetEntity(host) = ok %v, deleted %v", ok, deleted)
		}
		direct := telemetrykeys.Derive(g, hostID, ent)
		if len(host.Keys) != len(direct.Keys) {
			t.Fatalf("GraphQL returned %d keys, Derive returned %d", len(host.Keys), len(direct.Keys))
		}
		for i, want := range direct.Keys {
			got := host.Keys[i]
			if got.Key != want.Key || got.Value != want.Value || got.MetricLabel != want.MetricLabel || got.Source != want.Source {
				t.Errorf("key %d = %+v, want %+v", i, got, want)
			}
			if want.Note == "" {
				if got.Note != nil {
					t.Errorf("key %q note = %q, want null", got.Key, *got.Note)
				}
			} else if got.Note == nil || *got.Note != want.Note {
				t.Errorf("key %q note = %v, want %q", got.Key, got.Note, want.Note)
			}
		}
		if host.Guidance != direct.Guidance {
			t.Errorf("GraphQL guidance = %q, Derive guidance = %q", host.Guidance, direct.Guidance)
		}
	})
}
