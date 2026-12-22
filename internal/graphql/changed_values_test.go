package graphql_test

import (
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
)

const recentChangesChangedValuesQuery = `{
	recentChanges(window: "1h") {
		edges {
			node {
				changeType
				changedValues {
					key
					beforeKnown
					before { key value type }
					after { key value type }
				}
			}
		}
	}
}`

const graphDiffChangedValuesQuery = `query GraphDiffChangedValues($from: String!) {
	graphDiff(from: $from) {
		entitiesChanged {
			entity { id }
			changedKeys
			changedValues { key beforeKnown before { value } after { value } }
		}
	}
}`

type changedValuesAttr struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Type  string `json:"type"`
}

type changedValuesChange struct {
	Key         string             `json:"key"`
	BeforeKnown bool               `json:"beforeKnown"`
	Before      *changedValuesAttr `json:"before"`
	After       *changedValuesAttr `json:"after"`
}

type changedValuesDiffEndpoint struct {
	Value string `json:"value"`
}

type changedValuesDiffEntry struct {
	Key         string                     `json:"key"`
	BeforeKnown bool                       `json:"beforeKnown"`
	Before      *changedValuesDiffEndpoint `json:"before"`
	After       *changedValuesDiffEndpoint `json:"after"`
}

type changedValuesEntityDiff struct {
	Entity struct {
		ID string `json:"id"`
	} `json:"entity"`
	ChangedKeys   []string                 `json:"changedKeys"`
	ChangedValues []changedValuesDiffEntry `json:"changedValues"`
}

type changedValuesGraphDiff struct {
	GraphDiff struct {
		EntitiesChanged []changedValuesEntityDiff `json:"entitiesChanged"`
	} `json:"graphDiff"`
}

func TestRecentChangesChangedValues(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	var resp struct {
		RecentChanges struct {
			Edges []struct {
				Node struct {
					ChangeType    string                `json:"changeType"`
					ChangedValues []changedValuesChange `json:"changedValues"`
				} `json:"node"`
			} `json:"edges"`
		} `json:"recentChanges"`
	}
	c.MustPost(recentChangesChangedValuesQuery, &resp)

	if len(resp.RecentChanges.Edges) == 0 {
		t.Fatalf("recentChanges returned no edges, want at least one")
	}

	stateChanges := 0
	for i, edge := range resp.RecentChanges.Edges {
		values := edge.Node.ChangedValues
		if edge.Node.ChangeType != "ENTITY_STATE_CHANGED" {
			if values == nil {
				t.Fatalf("edge %d (changeType %s) has a null changedValues list, want an empty list", i, edge.Node.ChangeType)
			}
			if len(values) != 0 {
				t.Fatalf("edge %d (changeType %s) has %d changedValues, want 0: %+v", i, edge.Node.ChangeType, len(values), values)
			}
			continue
		}

		stateChanges++
		if len(values) != 1 {
			t.Fatalf("state-change edge has %d changedValues, want exactly one: %+v", len(values), values)
		}
		vc := values[0]
		if vc.Key != "status" {
			t.Fatalf("state-change changedValues key = %q, want %q", vc.Key, "status")
		}
		if !vc.BeforeKnown {
			t.Fatalf("state-change changedValues beforeKnown = false, want true")
		}
		if vc.Before == nil {
			t.Fatalf("state-change changedValues before = nil, want status=up")
		}
		if vc.After == nil {
			t.Fatalf("state-change changedValues after = nil, want status=down")
		}
		if vc.Before.Value != "up" {
			t.Fatalf("state-change changedValues before value = %q, want %q", vc.Before.Value, "up")
		}
		if vc.After.Value != "down" {
			t.Fatalf("state-change changedValues after value = %q, want %q", vc.After.Value, "down")
		}
	}
	if stateChanges != 1 {
		t.Fatalf("found %d ENTITY_STATE_CHANGED edges, want exactly one", stateChanges)
	}
}

func TestGraphDiffChangedValues(t *testing.T) {
	s := newStack(t)
	c := s.client(t)

	var resp changedValuesGraphDiff
	from := t0.Add(30 * time.Second).Format(time.RFC3339)
	c.MustPost(graphDiffChangedValuesQuery, &resp, client.Var("from", from))

	if len(resp.GraphDiff.EntitiesChanged) != 1 {
		t.Fatalf("entitiesChanged has %d entries, want exactly one: %+v", len(resp.GraphDiff.EntitiesChanged), resp.GraphDiff.EntitiesChanged)
	}
	changed := resp.GraphDiff.EntitiesChanged[0]

	hasStatusKey := false
	for _, key := range changed.ChangedKeys {
		if key == "status" {
			hasStatusKey = true
		}
	}
	if !hasStatusKey {
		t.Fatalf("changedKeys = %v, want them to include %q", changed.ChangedKeys, "status")
	}

	if len(changed.ChangedValues) != 1 {
		t.Fatalf("changedValues has %d entries, want exactly one: %+v", len(changed.ChangedValues), changed.ChangedValues)
	}
	vc := changed.ChangedValues[0]
	if vc.Key != "status" {
		t.Fatalf("changedValues key = %q, want %q", vc.Key, "status")
	}
	if !vc.BeforeKnown {
		t.Fatalf("changedValues beforeKnown = false, want true")
	}
	if vc.Before == nil {
		t.Fatalf("changedValues before = nil, want status=up")
	}
	if vc.After == nil {
		t.Fatalf("changedValues after = nil, want status=down")
	}
	if vc.Before.Value != "up" {
		t.Fatalf("changedValues before value = %q, want %q", vc.Before.Value, "up")
	}
	if vc.After.Value != "down" {
		t.Fatalf("changedValues after value = %q, want %q", vc.After.Value, "down")
	}

	var earlier changedValuesGraphDiff
	earlierFrom := t0.Add(-time.Minute).Format(time.RFC3339)
	c.MustPost(graphDiffChangedValuesQuery, &earlier, client.Var("from", earlierFrom))

	if len(earlier.GraphDiff.EntitiesChanged) != 0 {
		t.Fatalf("entitiesChanged from %s has %d entries, want 0 (the host is created, not changed, in that window): %+v",
			earlierFrom, len(earlier.GraphDiff.EntitiesChanged), earlier.GraphDiff.EntitiesChanged)
	}
}
