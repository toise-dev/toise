package resolvers

import "github.com/toise-dev/toise/internal/model"

func eventMatchesEntityType(ev model.Event, entityType string) bool {
	if entityType == "" {
		return true
	}
	if ev.Entity == nil {
		return false
	}
	return ev.Entity.Entity.Type == model.StoredType(entityType)
}
