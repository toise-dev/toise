package resolvers

import (
	"context"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/telemetrykeys"
)

// TelemetryKeys derives the keys that join this entity to its metrics and logs.
func (r *entityResolver) TelemetryKeys(_ context.Context, obj *generated.Entity) (*generated.TelemetryKeys, error) {
	id := model.EntityID(obj.ID)
	ent, ok, _ := r.Graph.GetEntity(id)
	if !ok {
		return nil, nil
	}

	derived := telemetrykeys.Derive(r.Graph, id, ent)
	out := &generated.TelemetryKeys{
		Keys:     []generated.TelemetryKey{},
		Guidance: derived.Guidance,
	}
	for _, key := range derived.Keys {
		converted := generated.TelemetryKey{
			Key:         key.Key,
			Value:       key.Value,
			MetricLabel: key.MetricLabel,
			Source:      key.Source,
		}
		if key.Note != "" {
			note := key.Note
			converted.Note = &note
		}
		out.Keys = append(out.Keys, converted)
	}
	return out, nil
}
