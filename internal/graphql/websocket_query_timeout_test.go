package graphql_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
)

type timeoutBlockingStore struct {
	resolvers.EventReader
}

func (s *timeoutBlockingStore) ScanByTimeRange(ctx context.Context, _, _ time.Time, _ func(model.Event) error) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestWebSocketQueryIsBoundedByTheTimeout(t *testing.T) {
	base := newStack(t)
	blocking := &timeoutBlockingStore{EventReader: base.res.Store}
	resolver := *base.res
	resolver.Store = blocking

	ts := httptest.NewServer(graphql.NewHandler(&resolver, graphql.Config{
		Timeout: 200 * time.Millisecond,
	}))
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")
	dialer := websocket.Dialer{Subprotocols: []string{"graphql-transport-ws"}}
	conn, _, err := dialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("websocket dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if err = conn.WriteJSON(map[string]any{"type": "connection_init"}); err != nil {
		t.Fatalf("write connection_init: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var ack struct {
		Type string `json:"type"`
	}
	if err = conn.ReadJSON(&ack); err != nil {
		t.Fatalf("read connection_ack: %v", err)
	}
	if ack.Type != "connection_ack" {
		t.Fatalf("first message type = %q, want connection_ack", ack.Type)
	}

	err = conn.WriteJSON(map[string]any{
		"id":   "timeout-query",
		"type": "subscribe",
		"payload": map[string]any{
			"query": `query {
				graphScope(asOf: "2026-01-01T00:00:00Z") {
					entities
				}
			}`,
		},
	})
	if err != nil {
		t.Fatalf("write subscribe: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var msg struct {
			Type    string `json:"type"`
			Payload struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
			} `json:"payload"`
		}
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("query was not terminated by the configured timeout: %v", err)
		}

		switch msg.Type {
		case "error":
			t.Fatal("the query was rejected before reaching the store")
		case "next":
			if len(msg.Payload.Errors) == 1 && strings.Contains(msg.Payload.Errors[0].Message, "deadline exceeded") {
				return
			}
			t.Fatalf("unexpected answer: %+v", msg.Payload)
		case "ping":
			if err := conn.WriteJSON(map[string]any{"type": "pong"}); err != nil {
				t.Fatalf("write pong: %v", err)
			}
		case "complete":
			t.Fatal("query completed without an error; ScanByTimeRange was not bounded by the timeout")
		}
	}
}
