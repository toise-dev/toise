package mcp

import (
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/traverse"
)

func resolveEndpoint(g Graph, endpoint model.Entity) (model.Entity, bool) {
	return traverse.ResolveEndpoint(g, endpoint)
}
