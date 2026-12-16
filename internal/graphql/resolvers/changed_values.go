package resolvers

import (
	"context"
	"fmt"

	"github.com/toise-dev/toise/internal/graphql/generated"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/netdiff"
)

func valueChangesToGQL(in []netdiff.ValueChange) []generated.ValueChange {
	out := make([]generated.ValueChange, 0, len(in))
	for _, c := range in {
		vc := generated.ValueChange{Key: c.Key, BeforeKnown: c.BeforeKnown}
		if c.Before != nil {
			val, t := valueToGQL(*c.Before)
			vc.Before = &generated.Attribute{Key: c.Key, Value: val, Type: t}
		}
		if c.After != nil {
			val, t := valueToGQL(*c.After)
			vc.After = &generated.Attribute{Key: c.Key, Value: val, Type: t}
		}
		out = append(out, vc)
	}
	return out
}

func attributeChangeEvent(ee *model.EntityEvent) bool {
	return ee.ChangeType == model.EntityAttributeUpdated || ee.ChangeType == model.EntityStateChanged
}

func fillChangedValues(ctx context.Context, r netdiff.BeforeReader, page []model.Event, seqs []uint64, edges []generated.ChangeEdge) error {
	for i := range page {
		ev := page[i]
		if ev.Entity == nil || !attributeChangeEvent(ev.Entity) {
			continue
		}
		before, ok, err := r.EntityBefore(ctx, ev.Entity.Entity.ID, seqs[i])
		if err != nil {
			return fmt.Errorf("reading state before change %s: %w", eventID(ev), err)
		}
		var prev []model.KeyValue
		if ok {
			prev = before.Attributes
		}
		edges[i].Node.ChangedValues = valueChangesToGQL(netdiff.AttributeChanges(ev.Entity.Entity.Type, prev, ev.Entity.Entity.Attributes, ok, ev.Entity.ChangedKeys))
	}
	return nil
}
