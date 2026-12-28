package graphql_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
)

type pastFleetStore struct {
	resolvers.EventReader
	events []model.Event
	scans  atomic.Int64
}

func (s *pastFleetStore) ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error {
	s.scans.Add(1)
	for i := range s.events {
		if err := ctx.Err(); err != nil {
			return err
		}
		at, _ := s.events[i].Times()
		if !at.Before(start) && at.Before(end) {
			if err := fn(s.events[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func fleetEvents(at time.Time) []model.Event {
	events := make([]model.Event, 0, 1200)
	for i := 0; i < 300; i++ {
		events = append(events, model.Event{Entity: &model.EntityEvent{
			EventID:    fmt.Sprintf("evt-host-%03d", i),
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:       model.EntityID(fmt.Sprintf("host-h-%03d", i)),
				Type:     model.TypeHost,
				Identity: []model.KeyValue{kv("host.id", fmt.Sprintf("h-%03d", i))},
			},
			EventTime: at,
		}})
	}
	for i := 0; i < 300; i++ {
		events = append(events, model.Event{Entity: &model.EntityEvent{
			EventID:    fmt.Sprintf("evt-iface-%03d", i),
			ChangeType: model.EntityCreated,
			Entity: model.Entity{
				ID:   model.EntityID(fmt.Sprintf("iface-%03d", i)),
				Type: model.TypeNetworkInterface,
				Identity: []model.KeyValue{
					kv("host.id", fmt.Sprintf("h-%03d", i)),
					kv("interface.name", "eth0"),
				},
			},
			EventTime: at,
		}})
	}
	for i := 0; i < 299; i++ {
		events = append(events, model.Event{Relation: &model.RelationEvent{
			EventID:    fmt.Sprintf("rel-depends-%03d", i),
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:   model.RelationID(fmt.Sprintf("rel-depends-%03d", i)),
				Type: model.RelDependsOn,
				From: model.EntityID(fmt.Sprintf("host-h-%03d", i)),
				To:   model.EntityID(fmt.Sprintf("host-h-%03d", i+1)),
			},
			EventTime: at,
		}})
	}
	for i := 0; i < 300; i++ {
		events = append(events, model.Event{Relation: &model.RelationEvent{
			EventID:    fmt.Sprintf("rel-iface-%03d", i),
			ChangeType: model.RelationAdded,
			Relation: model.Relation{
				ID:   model.RelationID(fmt.Sprintf("rel-iface-%03d", i)),
				Type: model.RelHasInterface,
				From: model.EntityID(fmt.Sprintf("host-h-%03d", i)),
				To:   model.EntityID(fmt.Sprintf("iface-%03d", i)),
			},
			EventTime: at,
		}})
	}
	return events
}

type pastQuery struct {
	name  string
	query string
}

func fleetQueries(asOf string) []pastQuery {
	return []pastQuery{
		{"entities page", fmt.Sprintf(`{ entities(first: 200, asOf: %q) { totalCount edges { node { id type identityFingerprint } } } }`, asOf)},
		{"entities by match", fmt.Sprintf(`{ entities(filter: {match: [{key: "host.id", value: "h-007"}]}, asOf: %q) { totalCount edges { node { id type } } } }`, asOf)},
		{"entity by handle", fmt.Sprintf(`{ entity(id: "host:host.id=h-001", asOf: %q) { id type identityFingerprint } }`, asOf)},
		{"relations page", fmt.Sprintf(`{ relations(first: 200, asOf: %q) { totalCount edges { node { id type } } } }`, asOf)},
		{"graphScope", fmt.Sprintf(`{ graphScope(asOf: %q) { entities relations } }`, asOf)},
		{"groupSummary", fmt.Sprintf(`{ groupSummary(key: "host.id", asOf: %q) { key totalEntities totalRelations } }`, asOf)},
		{"impact", fmt.Sprintf(`{ impact(id: "host-h-010", asOf: %q) { total truncated aliases impacted { depth entity { id } } } }`, asOf)},
		{"path", fmt.Sprintf(`{ path(from: "host-h-000", to: "host-h-010", asOf: %q) { reachable hops maxHops path { entity { id } } } }`, asOf)},
		{"canonical", fmt.Sprintf(`{ canonical(id: "host-h-010", asOf: %q) { aliases { id } } }`, asOf)},
	}
}

func postConcurrent(h http.Handler, q pastQuery) (string, error) {
	body, err := json.Marshal(map[string]string{"query": q.query})
	if err != nil {
		return "", fmt.Errorf("marshal: %w", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Body.String(), nil
}

func postQueryOn(t *testing.T, h http.Handler, q pastQuery) string {
	t.Helper()
	body, err := postConcurrent(h, q)
	if err != nil {
		t.Fatalf("%s: %v", q.name, err)
	}
	return body
}

func newFleetHandler(t *testing.T, events []model.Event) (http.Handler, *pastFleetStore) {
	t.Helper()
	resolver := *newStack(t).res
	fleet := &pastFleetStore{EventReader: resolver.Store, events: events}
	resolver.Store = fleet
	return graphql.NewHandler(&resolver, graphql.Config{Timeout: 30 * time.Second}), fleet
}

func TestDifferentQueriesReadOneSharedGraph(t *testing.T) {
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	asOf := at.Add(time.Minute).Format(time.RFC3339)
	queries := fleetQueries(asOf)
	events := fleetEvents(at)

	expected := make([]string, len(queries))
	for i, q := range queries {
		freshHandler, _ := newFleetHandler(t, events)
		expected[i] = postQueryOn(t, freshHandler, q)
		if strings.Contains(expected[i], "errors") {
			t.Fatalf("%s: response contains errors: %s", q.name, expected[i])
		}
	}

	sharedHandler, fleet := newFleetHandler(t, events)
	warm := postQueryOn(t, sharedHandler, pastQuery{"warm", fmt.Sprintf(`{ graphScope(asOf: %q) { entities relations } }`, asOf)})
	if strings.Contains(warm, "errors") {
		t.Fatalf("warm: response contains errors: %s", warm)
	}

	sem := make(chan struct{}, 3)
	for round := 0; round < 4; round++ {
		var wg sync.WaitGroup
		for i := range queries {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				body, err := postConcurrent(sharedHandler, queries[idx])
				if err != nil {
					t.Errorf("%s: %v", queries[idx].name, err)
					return
				}
				if body != expected[idx] {
					t.Errorf("%s: body mismatch\n got: %s\nwant: %s", queries[idx].name, body, expected[idx])
				}
			}(i)
		}
		wg.Wait()
	}

	if got := fleet.scans.Load(); got != 1 {
		t.Fatalf("scans = %d, want 1", got)
	}
}
