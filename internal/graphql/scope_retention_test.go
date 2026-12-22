package graphql_test

import (
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"

	"github.com/toise-dev/toise/internal/graphql"
)

func TestGraphScopeRetention(t *testing.T) {
	duration := func(d time.Duration) func() time.Duration {
		return func() time.Duration { return d }
	}

	tests := []struct {
		name      string
		retention func() time.Duration
		want      string
		wantNull  bool
	}{
		{
			name:     "nil retention",
			wantNull: true,
		},
		{
			name:      "zero retention",
			retention: duration(0),
			wantNull:  true,
		},
		{
			name:      "whole hours",
			retention: duration(720 * time.Hour),
			want:      "720h",
		},
		{
			name:      "fractional hours",
			retention: duration(90 * time.Minute),
			want:      "1h30m0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newStack(t)
			st.res.Retention = tt.retention
			c := client.New(graphql.NewHandler(st.res, graphql.Config{}))

			var resp struct {
				GraphScope struct {
					Retention *string
				}
			}
			c.MustPost(`{ graphScope { retention } }`, &resp)

			if tt.wantNull {
				if resp.GraphScope.Retention != nil {
					t.Fatalf("retention = %q, want null", *resp.GraphScope.Retention)
				}
				return
			}
			if resp.GraphScope.Retention == nil {
				t.Fatalf("retention is null, want %q", tt.want)
			}
			if got := *resp.GraphScope.Retention; got != tt.want {
				t.Fatalf("retention = %q, want %q", got, tt.want)
			}
		})
	}
}
