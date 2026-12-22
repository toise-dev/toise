package mcp

import (
	"github.com/toise-dev/toise/internal/hostclaim"
	"github.com/toise-dev/toise/internal/model"
)

// HostClaims is the receiving node's view of which agents report one
// host.id. The log does not record which agent sent an event, so this is
// only what this node saw; AgentsOf returns nil when this node never saw
// the host.
type HostClaims = hostclaim.Agents

// SetHostClaims stores the host claim lookup and returns the server for chaining.
func (s *Server) SetHostClaims(c HostClaims) *Server {
	s.hostClaims = c
	return s
}

type HostClaimOut struct {
	Message   string   `json:"message" jsonschema:"One sentence naming what is claimed twice and what it means for this host's attributes and edges."`
	Producers []string `json:"producers,omitempty" jsonschema:"The agents (service.instance.id) reporting this host.id; present when several do."`
	HostIDs   []string `json:"host_ids,omitempty" jsonschema:"The host.id values of live hosts sharing this host's name; present when several do."`
	FormerIDs []string `json:"former_host_ids,omitempty" jsonschema:"The host.id values this host replaced under its name in the last 30 days of the event log: they were deleted after appearing before it; present only on the replacing host."`
}

func (s *Server) hostClaimFor(e model.Entity, asOf string) *HostClaimOut {
	if asOf != "" {
		return nil
	}
	claim := hostclaim.For(e, s.hostClaims, s.graph)
	if claim == nil {
		return nil
	}
	return &HostClaimOut{
		Message:   claim.Message,
		Producers: claim.Producers,
		HostIDs:   claim.HostIDs,
		FormerIDs: claim.FormerIDs,
	}
}
