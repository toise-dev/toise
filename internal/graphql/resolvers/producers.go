package resolvers

import (
	"context"
	"sort"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
)

func agentEntity(r *queryResolver, producer string) (fingerprint, version *string) {
	if r.Graph == nil {
		return nil, nil
	}

	handle := "service.instance:service.instance.id=" + producer
	id, ok := r.Graph.ResolveHandle(handle)
	if !ok {
		return nil, nil
	}

	e, found, deleted := r.Graph.GetEntity(id)
	if !found || deleted || e.Type != model.TypeServiceInstance {
		return nil, nil
	}

	identityFingerprint := e.IdentityHash()
	fingerprint = &identityFingerprint

	key := model.StoredKey(model.TypeServiceInstance, "service.version")
	for _, attr := range e.Attributes {
		if attr.Key != key {
			continue
		}
		if value := attr.Value.Display(); value != "" {
			version = &value
		}
		break
	}

	return fingerprint, version
}

func (r *queryResolver) Producers(ctx context.Context) ([]generated.ProducerSeen, error) {
	if r.Engine == nil {
		return []generated.ProducerSeen{}, nil
	}

	rows := r.Engine.ProducerLastSeen()
	now := r.now()

	out := make([]generated.ProducerSeen, 0, len(rows))
	for _, row := range rows {
		age := int(now.Sub(row.LastSeen) / time.Second)
		if age < 0 {
			age = 0
		}

		fingerprint, version := agentEntity(r, row.Producer)
		out = append(out, generated.ProducerSeen{
			Producer:          row.Producer,
			Scope:             row.Scope,
			LastSeen:          row.LastSeen.UTC().Format(time.RFC3339Nano),
			AgeSeconds:        age,
			Version:           version,
			EntityFingerprint: fingerprint,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Producer != out[j].Producer {
			return out[i].Producer < out[j].Producer
		}
		return out[i].Scope < out[j].Scope
	})

	return out, nil
}
