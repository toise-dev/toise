package main

import (
	"github.com/toise-dev/toise/internal/projection"
)

type hostClaimsLookup interface {
	AgentsOf(hostID string) []string
}

type producerConflictLookup interface {
	ConflictingHosts(producer string) []string
}

type mergedHostClaims struct {
	live  hostClaimsLookup
	graph *projection.Graph
}

func (m mergedHostClaims) AgentsOf(hostID string) []string {
	if m.live != nil {
		if producers := m.live.AgentsOf(hostID); len(producers) > 0 {
			return producers
		}
	}
	if m.graph == nil {
		return nil
	}
	return m.graph.ProducerHostClaims().SharedHost[hostID]
}

type mergedProducerConflicts struct {
	live  producerConflictLookup
	graph *projection.Graph
}

func (m mergedProducerConflicts) ConflictingHosts(producer string) []string {
	if m.live != nil {
		if hosts := m.live.ConflictingHosts(producer); len(hosts) > 0 {
			return hosts
		}
	}
	if m.graph == nil {
		return nil
	}
	return m.graph.ProducerHostClaims().SharedInstance[producer]
}

func mergeProducerClaimCounts(counts map[string]map[string]int, tenant string, c projection.ProducerHostClaims) {
	if counts[tenant] == nil {
		counts[tenant] = map[string]int{}
	}
	tenantCounts := counts[tenant]
	if tenantCounts["shared_host_id"] <= 0 {
		tenantCounts["shared_host_id"] = len(c.SharedHost)
	}
	if tenantCounts["shared_instance_id"] <= 0 {
		tenantCounts["shared_instance_id"] = len(c.SharedInstance)
	}
	tenantCounts["indeterminate_producers"] = len(c.Indeterminate)
	tenantCounts["producer_claims_truncated"] = 0
	if c.Truncated {
		tenantCounts["producer_claims_truncated"] = 1
	}
}
