package mcp

import (
	"context"
	"testing"
)

func TestDescribeSchemaKeyAliasesCarryTheTypeAlias(t *testing.T) {
	g, st := newFixture()
	_, out, err := New(g, st).describeSchema(context.Background(), nil, DescribeSchemaInput{})
	if err != nil {
		t.Fatalf("describeSchema: %v", err)
	}
	kinds := map[string]int{}
	var typeRow *KeyAliasInfo
	for i, a := range out.KeyAliases {
		kinds[a.Kind]++
		if a.Kind == "entity_type" {
			typeRow = &out.KeyAliases[i]
		}
	}
	if typeRow == nil || typeRow.EntityType != "" || typeRow.Stored != "pod" || typeRow.Public != "k8s.pod" {
		t.Fatalf("no entity_type row pod -> k8s.pod in %+v", out.KeyAliases)
	}
	if kinds["attribute"] != 9 || kinds["relation_attribute"] != 2 {
		t.Errorf("kinds = %v, want 9 attribute rows and 2 relation_attribute rows", kinds)
	}
}
