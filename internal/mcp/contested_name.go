package mcp

import (
	"sort"
	"strings"

	"github.com/toise-dev/toise/internal/model"
)

// ContestedNames reports, for a live entity, the display names it has been
// alternating between recently; nil/empty when fewer than two.
type ContestedNames interface {
	ContestedDisplayNamesOf(id model.EntityID) []string
}

// SetContestedNames stores the contested-name lookup and returns the server
// for chaining.
func (s *Server) SetContestedNames(c ContestedNames) *Server {
	s.contested = c
	return s
}

type ContestedNameOut struct {
	Message string   `json:"message" jsonschema:"One sentence naming the alternating values and what they mean for reading this entity."`
	Names   []string `json:"names" jsonschema:"The display names this entity has alternated between recently, sorted."`
}

func (s *Server) contestedNameFor(e model.Entity, asOf string) *ContestedNameOut {
	if s.contested == nil || asOf != "" {
		return nil
	}
	names := s.contested.ContestedDisplayNamesOf(e.ID)
	if len(names) < 2 {
		return nil
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	return &ContestedNameOut{
		Message: "This entity's display name has been alternating between " +
			strings.Join(sorted, ", ") +
			", which means two real resources resolve to this one identity and each producer rewrites it in turn, so its attributes describe either of them depending on the moment; live state, never rebuilt for an as_of read.",
		Names: sorted,
	}
}
