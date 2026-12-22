package graphql_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

const pastReadQuery = `{"query":"{ graphScope(asOf: \"2026-01-01T00:00:00Z\") { entities } }"}`

type refusalStore struct {
	resolvers.EventReader
	started, ended chan struct{}
	once           sync.Once
}

func (s *refusalStore) ScanByTimeRange(ctx context.Context, _, _ time.Time, _ func(model.Event) error) error {
	s.once.Do(func() { close(s.started) })
	<-ctx.Done()
	close(s.ended)
	return ctx.Err()
}

func TestRefusedPastReadSaysWhatToDo(t *testing.T) {
	base := newStack(t)
	store := &refusalStore{
		EventReader: base.res.Store,
		started:     make(chan struct{}),
		ended:       make(chan struct{}),
	}
	resolver := *base.res
	resolver.Store = store

	ts := httptest.NewServer(graphql.NewHandler(&resolver, graphql.Config{
		Timeout: 400 * time.Millisecond,
	}))
	defer ts.Close()

	resp, err := http.Post(ts.URL, "application/json", strings.NewReader(pastReadQuery))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	var body struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(body.Errors) != 1 {
		t.Fatalf("got %d errors, want exactly one: %+v", len(body.Errors), body.Errors)
	}
	message := body.Errors[0].Message
	if !strings.Contains(message, "2026-01-01T00:00:00Z") ||
		!strings.Contains(message, "fewer instants") {
		t.Fatalf("error message %q does not explain the refusal", message)
	}
}

func TestAbandonedGraphQLPastReadFreesItsSlot(t *testing.T) {
	base := newStack(t)
	store := &refusalStore{
		EventReader: base.res.Store,
		started:     make(chan struct{}),
		ended:       make(chan struct{}),
	}
	resolver := *base.res
	resolver.Store = store

	ts := httptest.NewServer(graphql.NewHandler(&resolver, graphql.Config{
		Timeout: 30 * time.Second,
	}))
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, strings.NewReader(pastReadQuery))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	select {
	case <-store.started:
	case <-time.After(3 * time.Second):
		t.Fatal("past read did not start")
	}
	cancel()
	select {
	case <-store.ended:
	case <-time.After(3 * time.Second):
		t.Fatal("past read did not observe cancellation")
	}

	projectionCtx, projectionCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer projectionCancel()
	if _, err := projection.At(projectionCtx, base.res.Store, time.Now()); err != nil {
		t.Fatalf("projection slot is still occupied: %v", err)
	}
}
