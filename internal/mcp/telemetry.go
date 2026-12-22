package mcp

import (
	"context"
	"fmt"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/toise-dev/toise/internal/telemetrykeys"
)

// --- telemetry_keys ---

// TelemetryKeysInput names the entity.
type TelemetryKeysInput struct {
	EntityID string `json:"entity_id" jsonschema:"the entity whose telemetry join keys to derive, by identity_fingerprint (preferred, stable across replicas), by identity written inline as type:key=value, or by id"`
	AsOf     string `json:"as_of,omitempty" jsonschema:"RFC 3339 instant: derive the keys from the graph as it was then (event-time), instead of now — COSTLY: this is a full REPLAY of the event log from the origin into a fresh graph, not a filter. Its cost tracks the size of this tenant's log, NOT how far back you asked: two minutes costs the same as twenty-four hours. The past graphs held at once are bounded, across every tenant and surface, to four or half the CPUs if that is more; the others wait. A request that gets no turn, or cannot finish in time, returns an error naming the instant: ask for fewer instants, or retry. Never one per displayed row. A live read is in memory and entity_history is a linear range read: neither is in this class"`
}

// TelemetryKey is one attribute usable to find the entity's metrics and logs.
type TelemetryKey struct {
	Key         string `json:"key" jsonschema:"the OTel resource attribute name, e.g. host.id"`
	Value       string `json:"value"`
	MetricLabel string `json:"metric_label" jsonschema:"the key as Prometheus-style backends usually spell it (dots flattened to underscores); log pipelines usually keep the dotted form"`
	Source      string `json:"source" jsonschema:"where the key comes from: identity, attribute, or a related entity reached via a relation"`
	Note        string `json:"note,omitempty" jsonschema:"caveat for using this key correctly"`
}

// TelemetryKeysOutput carries the join keys and how to use them.
type TelemetryKeysOutput struct {
	Graph    GraphMeta      `json:"graph" jsonschema:"what the answering graph holds and how fresh it is; read this before treating absence as fact"`
	Entity   Entity         `json:"entity"`
	Keys     []TelemetryKey `json:"keys"`
	Guidance string         `json:"guidance" jsonschema:"how to apply the keys against metric and log backends"`
}

func (s *Server) telemetryKeys(ctx context.Context, _ *mcpsdk.CallToolRequest, in TelemetryKeysInput) (*mcpsdk.CallToolResult, TelemetryKeysOutput, error) {
	if in.EntityID == "" {
		return nil, TelemetryKeysOutput{}, fmt.Errorf("an entity_id is required")
	}
	g, err := s.graphAt(ctx, in.AsOf)
	if err != nil {
		return nil, TelemetryKeysOutput{}, err
	}
	entID, ok := g.ResolveHandle(in.EntityID)
	if !ok {
		return nil, TelemetryKeysOutput{}, s.notFoundMsg(in.EntityID, in.AsOf)
	}
	ent, ok, deleted := g.GetEntity(entID)
	if !ok {
		return nil, TelemetryKeysOutput{}, s.notFoundMsg(in.EntityID, in.AsOf)
	}

	out := TelemetryKeysOutput{Entity: entityOut(ent, deleted)}
	derived := telemetrykeys.Derive(g, entID, ent)
	for _, key := range derived.Keys {
		out.Keys = append(out.Keys, TelemetryKey{
			Key:         key.Key,
			Value:       key.Value,
			MetricLabel: key.MetricLabel,
			Source:      key.Source,
			Note:        key.Note,
		})
	}
	out.Guidance = derived.Guidance
	out.Graph = s.graphMeta(g, in.AsOf)
	return nil, out, nil
}
