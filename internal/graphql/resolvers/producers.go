package resolvers

import (
	"context"
	"sort"
	"time"

	"github.com/toise-dev/toise/internal/graphql/generated"
)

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
		out = append(out, generated.ProducerSeen{
			Producer:   row.Producer,
			Scope:      row.Scope,
			LastSeen:   row.LastSeen.UTC().Format(time.RFC3339Nano),
			AgeSeconds: age,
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
