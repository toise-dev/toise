package mcp

import (
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/netdiff"
)

// AttributeValue is a rendered attribute value. Before/After fields holding a
// nil *AttributeValue serialize as JSON null (no omitempty): "value absent at
// that instant" is a fact the reader must be able to see, distinct from a
// missing field.
type AttributeValue struct {
	Value string `json:"value"`
	Type  string `json:"type" jsonschema:"the value's type: string, int, double, bool, array or kvlist"`
}

// ValueChange pairs the value before a change with the value after it.
type ValueChange struct {
	Key         string          `json:"key" jsonschema:"the attribute key, in its public spelling"`
	Before      *AttributeValue `json:"before" jsonschema:"the value Toise held just before the change; null when the key did not exist then, but only if before_known is true"`
	BeforeKnown bool            `json:"before_known" jsonschema:"false when Toise no longer holds the state before this change (retention, or too far back in the log): before is then null and says nothing about whether the key existed"`
	After       *AttributeValue `json:"after" jsonschema:"the value after the change; null when the change removed the key"`
}

func attributeValueOut(v *model.Value) *AttributeValue {
	if v == nil {
		return nil
	}
	str, typ := valueString(*v)
	return &AttributeValue{Value: str, Type: typ}
}

func valueChangesOut(in []netdiff.ValueChange) []ValueChange {
	if len(in) == 0 {
		return nil
	}
	out := make([]ValueChange, len(in))
	for i, c := range in {
		out[i] = ValueChange{Key: c.Key, Before: attributeValueOut(c.Before), BeforeKnown: c.BeforeKnown, After: attributeValueOut(c.After)}
	}
	return out
}

func attributeChangeEvent(ee *model.EntityEvent) bool {
	if ee == nil {
		return false
	}
	return ee.ChangeType == model.EntityAttributeUpdated || ee.ChangeType == model.EntityStateChanged
}
