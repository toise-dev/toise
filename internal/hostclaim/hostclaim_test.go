package hostclaim

import (
	"testing"

	"github.com/toise-dev/toise/internal/projection"
)

func TestCoverageNote(t *testing.T) {
	tests := []struct {
		name   string
		claims projection.ProducerHostClaims
		want   string
	}{
		{
			name:   "complete attributed log",
			claims: projection.ProducerHostClaims{Complete: true},
			want:   "",
		},
		{
			name:   "incomplete log",
			claims: projection.ProducerHostClaims{Complete: false},
			want:   "the log does not cover the full 30-minute window: an absent producer proves nothing.",
		},
		{
			name: "events without producer",
			claims: projection.ProducerHostClaims{
				Complete:     true,
				Unattributed: 3,
			},
			want: "3 service instances wrote events with no producer: an absent producer proves nothing.",
		},
		{
			name: "truncated log",
			claims: projection.ProducerHostClaims{
				Complete:  true,
				Truncated: true,
			},
			want: "more producers spoke than are tracked: an absent producer proves nothing.",
		},
		{
			name: "all reasons",
			claims: projection.ProducerHostClaims{
				Complete:     false,
				Unattributed: 3,
				Truncated:    true,
			},
			want: "the log does not cover the full 30-minute window; 3 service instances wrote events with no producer; more producers spoke than are tracked: an absent producer proves nothing.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := coverageNote(tt.claims); got != tt.want {
				t.Fatalf("coverageNote() = %q, want %q", got, tt.want)
			}
		})
	}
}
