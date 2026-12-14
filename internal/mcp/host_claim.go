package mcp

import (
	"slices"

	"github.com/toise-dev/toise/internal/model"
)

// HostClaims reports who else claims a host's identity: the agents reporting
// one host.id, and the host.id values reporting one host name. Each lookup
// returns nil unless the identity is claimed twice.
type HostClaims interface {
	AgentsOf(hostID string) []string
	HostIDsNamed(name string) []string
	FormerHostIDsOf(name, hostID string) []string
}

// SetHostClaims stores the host claim lookup and returns the server for chaining.
func (s *Server) SetHostClaims(c HostClaims) *Server {
	s.hostClaims = c
	return s
}

type HostClaimOut struct {
	Message   string   `json:"message" jsonschema:"One sentence naming what is claimed twice and what it means for this host's attributes and edges."`
	Producers []string `json:"producers,omitempty" jsonschema:"The agents (service.instance.id) reporting this host.id; present when several do."`
	HostIDs   []string `json:"host_ids,omitempty" jsonschema:"The host.id values reporting this host's name; present when several do."`
	FormerIDs []string `json:"former_host_ids,omitempty" jsonschema:"The earlier host.id values this host's name reported under in the last 30 days, before this host replaced them; present only on the replacing host."`
}

func (s *Server) hostClaimFor(e model.Entity, asOf string) *HostClaimOut {
	if s.hostClaims == nil || asOf != "" || e.Type != model.TypeHost {
		return nil
	}
	var hostID, name string
	for _, kv := range e.Identity {
		if kv.Key == "host.id" {
			hostID = kv.Value.Str()
		}
	}
	for _, kv := range e.Attributes {
		if kv.Key == "host.name" {
			name = kv.Value.Str()
		}
	}
	var out HostClaimOut
	if hostID != "" {
		out.Producers = claimants(s.hostClaims.AgentsOf(hostID))
	}
	if name != "" {
		out.HostIDs = claimants(s.hostClaims.HostIDsNamed(name))
		if hostID != "" {
			out.FormerIDs = slices.Clone(s.hostClaims.FormerHostIDsOf(name, hostID))
		}
	}
	switch {
	case len(out.Producers) > 1 && len(out.HostIDs) > 1:
		out.Message = "Several agents report this host.id, and several host.id values report its name: machines share this identity, so its attributes and edges may belong to any of them."
	case len(out.Producers) > 1:
		out.Message = "Several agents report this host.id: machines cloned with one identity are held here as one host, so its attributes and edges may belong to any of them. Regenerate the identity on the clones."
	case len(out.HostIDs) > 1:
		out.Message = "Several host.id values report this host's name: one machine identified twice (a replacement or migration while the old identity still reports), or two machines sharing a name."
	case len(out.FormerIDs) > 0:
		out.Message = "This host's name took a new host.id in the last 30 days while the old one went silent: the machine was identified anew (hardware replaced, a migration, or a reinstall), and its history before lives under the old host. A same_as from the old host to this one joins them."
	default:
		return nil
	}
	return &out
}

func claimants(v []string) []string {
	if len(v) < 2 {
		return nil
	}
	out := slices.Clone(v)
	slices.Sort(out)
	return out
}
