package graphql_test

import (
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/change"
	"github.com/toise-dev/toise/internal/model"
)

func TestProducers(t *testing.T) {
	s := newStack(t)

	_, err := s.engine.ObserveEntity(change.EntityObservation{
		Type:      model.TypeHost,
		Identity:  []model.KeyValue{kv("host.id", "h-producers")},
		EventTime: t0,
		Producer:  "agent-a",
	})
	if err != nil {
		t.Fatalf("observe entity: %v", err)
	}

	var resp struct {
		Producers []struct {
			Producer   string `json:"producer"`
			Scope      string `json:"scope"`
			LastSeen   string `json:"lastSeen"`
			AgeSeconds int    `json:"ageSeconds"`
		} `json:"producers"`
	}
	s.client(t).MustPost(`{ producers { producer scope lastSeen ageSeconds } }`, &resp)

	var found bool
	for i, row := range resp.Producers {
		if i > 0 {
			prev := resp.Producers[i-1]
			if prev.Producer > row.Producer || (prev.Producer == row.Producer && prev.Scope > row.Scope) {
				t.Fatalf("rows not sorted by producer then scope: %v before %v", prev.Producer, row.Producer)
			}
		}
		if row.Producer != "agent-a" {
			continue
		}
		found = true
		if row.AgeSeconds != 120 {
			t.Errorf("ageSeconds = %d, want 120", row.AgeSeconds)
		}
		seen, err := time.Parse(time.RFC3339Nano, row.LastSeen)
		if err != nil {
			t.Fatalf("parse lastSeen %q: %v", row.LastSeen, err)
		}
		if !seen.Equal(t0) {
			t.Errorf("lastSeen = %v, want %v", seen, t0)
		}
	}
	if !found {
		t.Fatalf("no row for producer %q in %v", "agent-a", resp.Producers)
	}
}
