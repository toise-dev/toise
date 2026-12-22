package graphql_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/graphql"
	"github.com/toise-dev/toise/internal/graphql/resolvers"
	"github.com/toise-dev/toise/internal/model"
)

type countingStore struct {
	resolvers.EventReader
	scans atomic.Int64
}

func (s *countingStore) ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error {
	s.scans.Add(1)
	return s.EventReader.ScanByTimeRange(ctx, start, end, fn)
}

func pastInstantsQuery(instants []string, skipLast bool) string {
	var query strings.Builder
	if skipLast {
		query.WriteString("query($s: Boolean!) {\n")
	} else {
		query.WriteString("{\n")
	}
	for i, instant := range instants {
		fmt.Fprintf(&query, "  g%d: graphScope(asOf: %q) ", i, instant)
		if skipLast && i == len(instants)-1 {
			query.WriteString("@skip(if: $s) ")
		}
		query.WriteString("{ entities }\n")
	}
	query.WriteString("}\n")
	return query.String()
}

func TestDistinctPastInstantsAreRefusedUpFront(t *testing.T) {
	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	instants := make([]string, 5)
	for i := range instants {
		instants[i] = base.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
	}

	sameInstant := []string{
		base.Format(time.RFC3339),
		base.In(time.FixedZone("plus one", 60*60)).Format(time.RFC3339),
		base.Format(time.RFC3339),
		base.In(time.FixedZone("plus one", 60*60)).Format(time.RFC3339),
		base.Format(time.RFC3339),
	}

	const fragmentQuery = `
query Past($a0: String!, $a1: String!, $a2: String!, $a3: String!, $a4: String!) {
  ...PastInstants
}
fragment PastInstants on Query {
  g0: graphScope(asOf: $a0) { entities }
  g1: graphScope(asOf: $a1) { entities }
  g2: graphScope(asOf: $a2) { entities }
  g3: graphScope(asOf: $a3) { entities }
  g4: graphScope(asOf: $a4) { entities }
}`

	tests := []struct {
		name        string
		query       string
		variables   map[string]interface{}
		wantRefused bool
		wantScans   int64
	}{
		{
			name:        "five distinct instants",
			query:       pastInstantsQuery(instants, false),
			wantRefused: true,
			wantScans:   0,
		},
		{
			name:      "skipped instant does not count",
			query:     pastInstantsQuery(instants, true),
			variables: map[string]interface{}{"s": true},
			wantScans: 4,
		},
		{
			name:      "offsets identify one instant",
			query:     pastInstantsQuery(sameInstant, false),
			wantScans: 1,
		},
		{
			name:  "variables in a fragment",
			query: fragmentQuery,
			variables: map[string]interface{}{
				"a0": instants[0],
				"a1": instants[1],
				"a2": instants[2],
				"a3": instants[3],
				"a4": instants[4],
			},
			wantRefused: true,
			wantScans:   0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stack := newStack(t)
			resolver := *stack.res
			store := &countingStore{EventReader: resolver.Store}
			resolver.Store = store
			handler := graphql.NewHandler(&resolver, graphql.Config{Timeout: 10 * time.Second})

			body := map[string]interface{}{"query": test.query}
			if test.variables != nil {
				body["variables"] = test.variables
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(encoded))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)

			var response struct {
				Errors []struct {
					Message string `json:"message"`
				} `json:"errors"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode response: %v; body: %s", err, recorder.Body.String())
			}

			if test.wantRefused {
				if len(response.Errors) != 1 {
					t.Fatalf("got %d errors, want exactly one: %s", len(response.Errors), recorder.Body.String())
				}
				message := response.Errors[0].Message
				if !strings.Contains(message, "5 distinct") || !strings.Contains(message, "at most 4") {
					t.Fatalf("error %q does not explain the distinct-instant limit", message)
				}
			} else if len(response.Errors) != 0 {
				t.Fatalf("unexpected GraphQL errors: %s", recorder.Body.String())
			}
			if scans := store.scans.Load(); scans != test.wantScans {
				t.Fatalf("ScanByTimeRange called %d times, want %d", scans, test.wantScans)
			}
		})
	}
}
