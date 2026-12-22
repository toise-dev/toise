package hostclaim

import (
	"fmt"
	"slices"
	"strings"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

// Agents is which agents report one host.id: the receiving node's live view,
// completed from the event log on a node that did not receive the exports.
// AgentsOf returns nil when fewer than two agents claim the host.
type Agents interface {
	AgentsOf(hostID string) []string
}

type Names interface {
	HostNameClaims() projection.HostNameClaims
}

type Producers interface {
	ProducerHostClaims() projection.ProducerHostClaims
}

type Claim struct {
	Message   string
	Producers []string
	HostIDs   []string
	FormerIDs []string
	Coverage  string
}

func For(e model.Entity, agents Agents, graph any) *Claim {
	if e.Type != model.TypeHost {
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
	var out Claim
	if agents != nil && hostID != "" {
		out.Producers = claimants(agents.AgentsOf(hostID))
	}
	if c, ok := graph.(Names); ok {
		claims := c.HostNameClaims()
		if key := model.HostNameKey(name); key != "" && len(claims.Shared[key]) >= 2 {
			out.HostIDs = slices.Clone(claims.Shared[key])
		}
		if hostID != "" {
			out.FormerIDs = slices.Clone(claims.Replaced[hostID])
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
	if c, ok := graph.(Producers); ok {
		out.Coverage = coverageNote(c.ProducerHostClaims())
	}
	return &out
}

func coverageNote(c projection.ProducerHostClaims) string {
	if c.Complete && !c.Truncated && c.Unattributed == 0 {
		return ""
	}
	var reasons []string
	if !c.Complete {
		reasons = append(reasons, "the log does not cover the full 30-minute window")
	}
	if c.Unattributed > 0 {
		reasons = append(reasons, fmt.Sprintf("%d service instances wrote events with no producer", c.Unattributed))
	}
	if c.Truncated {
		reasons = append(reasons, "more producers spoke than are tracked")
	}
	return strings.Join(reasons, "; ") + ": an absent producer proves nothing."
}

func claimants(v []string) []string {
	if len(v) < 2 {
		return nil
	}
	out := slices.Clone(v)
	slices.Sort(out)
	return out
}
