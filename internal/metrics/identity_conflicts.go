package metrics

import "github.com/prometheus/client_golang/prometheus"

// NewIdentityConflicts exposes, per tenant and reason, how many identities are
// claimed twice right now: an agent key under several host.id
// (shared_instance_id), a host.id under several agents (shared_host_id), a
// host name under several live host.id (shared_host_name), and a host name
// that took a new host.id within 30 days while the old one is silent
// (replaced_host_id). indeterminate_producers counts agents heard recently
// whose own host cannot be read: neither a conflict nor proof of none.
func NewIdentityConflicts(counts func() map[string]map[string]int) prometheus.Collector {
	desc := prometheus.NewDesc(
		"toise_identity_conflicts",
		"Identities claimed twice. The shared_host_id and shared_instance_id reasons come from live ingestion when it has claims, and otherwise from the log: the heartbeat of the agent's own service instance and its runs_on edge to its host. producer_claims_truncated is 1 while more producers spoke than the rebuild tracks, so a missing claim proves nothing. indeterminate_producers counts heard producers whose own host is unreadable, meaning neither a conflict nor proof of no conflict. The log does not necessarily cover the full 30-minute window because of retention or pre-v0.33.0 events without a producer.",
		[]string{"tenant", "reason"}, nil,
	)
	return &identityConflicts{desc: desc, counts: counts}
}

type identityConflicts struct {
	desc   *prometheus.Desc
	counts func() map[string]map[string]int
}

func (c *identityConflicts) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

func (c *identityConflicts) Collect(ch chan<- prometheus.Metric) {
	if c.counts == nil {
		return
	}
	for tenant, reasons := range c.counts() {
		for reason, n := range reasons {
			ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(n), tenant, reason)
		}
	}
}
