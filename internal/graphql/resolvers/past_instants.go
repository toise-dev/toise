package resolvers

import (
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
)

// DistinctPastInstants counts the distinct, normalized as-of instants in an
// operation, including instants referenced through fragments. Selections skipped
// by GraphQL directives do not count.
func DistinctPastInstants(oc *graphql.OperationContext) int {
	if oc == nil || oc.Operation == nil {
		return 0
	}

	seen := make(map[string]struct{})
	// A fragment selects the same instants wherever it is spread: visiting it
	// once keeps nested spreads from multiplying the walk.
	visited := make(map[string]struct{})
	var walk func(ast.SelectionSet)
	walk = func(selections ast.SelectionSet) {
		for _, selection := range selections {
			switch node := selection.(type) {
			case *ast.Field:
				if pastInstantSelectionSkipped(node.Directives, oc.Variables) {
					continue
				}
				if raw, ok := node.ArgumentMap(oc.Variables)["asOf"]; ok {
					var value string
					switch v := raw.(type) {
					case string:
						value = v
					case *string:
						if v != nil {
							value = *v
						}
					}
					if value != "" {
						if instant, err := time.Parse(time.RFC3339, value); err == nil {
							seen[pastGraphCacheKey(instant)] = struct{}{}
						}
					}
				}
				walk(node.SelectionSet)
			case *ast.InlineFragment:
				if pastInstantSelectionSkipped(node.Directives, oc.Variables) {
					continue
				}
				walk(node.SelectionSet)
			case *ast.FragmentSpread:
				if pastInstantSelectionSkipped(node.Directives, oc.Variables) {
					continue
				}
				if _, done := visited[node.Name]; !done && node.Definition != nil {
					visited[node.Name] = struct{}{}
					walk(node.Definition.SelectionSet)
				}
			}
		}
	}

	walk(oc.Operation.SelectionSet)
	return len(seen)
}

func pastInstantSelectionSkipped(directives ast.DirectiveList, variables map[string]interface{}) bool {
	for _, directive := range directives {
		switch directive.Name {
		case "skip":
			skip, _ := directive.ArgumentMap(variables)["if"].(bool)
			if skip {
				return true
			}
		case "include":
			include, _ := directive.ArgumentMap(variables)["if"].(bool)
			if !include {
				return true
			}
		}
	}
	return false
}
