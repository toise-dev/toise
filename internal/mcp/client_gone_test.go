package mcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

const clientGoneFindEntitiesCall = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"find_entities","arguments":{"type":"host","as_of":"2026-01-01T00:00:00Z"}}}`

type blocking struct {
	EventReader
	started   chan struct{}
	ended     chan struct{}
	startOnce sync.Once
}

func (b *blocking) PruneHorizon() time.Time {
	return time.Time{}
}

func (b *blocking) ScanByTimeRange(ctx context.Context, _, _ time.Time, _ func(model.Event) error) error {
	if b.started != nil {
		b.startOnce.Do(func() { close(b.started) })
	}
	if b.ended == nil {
		return nil
	}
	<-ctx.Done()
	close(b.ended)
	return ctx.Err()
}

func TestAbandonedPastReadFreesItsSlot(t *testing.T) {
	base := newTestServer()
	reader := &blocking{
		EventReader: base.store,
		started:     make(chan struct{}),
		ended:       make(chan struct{}),
	}
	server := New(base.graph, reader)
	rpc := newClientGoneRPC(t, server.HTTPHandler())
	rpc.initialize(t)

	callCtx, cancelCall := context.WithCancel(context.Background())
	callReturned := make(chan struct{})
	t.Cleanup(func() {
		cancelCall()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-callReturned:
		case <-timer.C:
			t.Errorf("abandoned tools/call did not return")
		}
	})

	go func() {
		defer close(callReturned)
		_, _, _ = rpc.post(callCtx, clientGoneFindEntitiesCall)
	}()

	waitForClientGoneSignal(t, reader.started, "past-instant scan to start")
	cancelCall()
	waitForClientGoneSignal(t, reader.ended, "past-instant scan to end after client cancellation")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	instant := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	emptyReader := &blocking{EventReader: base.store}
	if _, err := projection.At(ctx, emptyReader, instant); err != nil {
		t.Fatalf("projection.At after abandoned read: %v", err)
	}
}

func TestPastReadRefusalNamesTheInstant(t *testing.T) {
	base := newTestServer()
	reader := &blocking{
		EventReader: base.store,
		ended:       make(chan struct{}),
	}
	server := New(base.graph, reader)
	server.timeout = 100 * time.Millisecond
	rpc := newClientGoneRPC(t, server.HTTPHandler())
	rpc.initialize(t)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	body, _, err := rpc.post(ctx, clientGoneFindEntitiesCall)
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}
	for _, want := range []string{"2026-01-01T00:00:00Z", "retry", `"isError":true`} {
		if !strings.Contains(body, want) {
			t.Errorf("tools/call response does not contain %q: %s", want, body)
		}
	}
}

func waitForClientGoneSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-signal:
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", description)
	}
}

type clientGoneRPC struct {
	url     string
	client  *http.Client
	session string
}

func newClientGoneRPC(t *testing.T, handler http.Handler) *clientGoneRPC {
	t.Helper()
	httpServer := httptest.NewServer(handler)
	client := httpServer.Client()
	t.Cleanup(client.CloseIdleConnections)
	t.Cleanup(httpServer.Close)
	return &clientGoneRPC{url: httpServer.URL, client: client}
}

func (c *clientGoneRPC) initialize(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, header, err := c.post(ctx, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"client-gone-test","version":"1"}}}`)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	c.session = header.Get("Mcp-Session-Id")
	if c.session == "" {
		t.Fatal("initialize response has no Mcp-Session-Id header")
	}
	if _, _, err := c.post(ctx, `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`); err != nil {
		t.Fatalf("notifications/initialized: %v", err)
	}
}

func (c *clientGoneRPC) post(ctx context.Context, payload string) (string, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, strings.NewReader(payload))
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return "", nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return "", resp.Header, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return string(body), resp.Header, fmt.Errorf("HTTP %s", resp.Status)
	}
	return string(body), resp.Header, nil
}
