package change

import (
	"maps"
	"slices"

	"github.com/toise-dev/toise/internal/model"
)

// ContestedDisplayNamesOf returns the distinct display names the live entity
// has been alternating between within its own liveness window, sorted, or nil
// when the entity is unknown or its display name has been stable so far.
func (e *Engine) ContestedDisplayNamesOf(id model.EntityID) []string {
	e.obsMu.Lock()
	defer e.obsMu.Unlock()
	c, ok := e.contested[id]
	if !ok || !c.contested {
		return nil
	}
	return slices.Sorted(maps.Keys(c.values))
}
