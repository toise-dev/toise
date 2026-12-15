package metrics

import "github.com/prometheus/client_golang/prometheus"

// NewIdentityConflicts exposes, per tenant and reason, how many identities are
// claimed twice right now: an agent key under several host.id
// (shared_instance_id), a host.id under several agents (shared_host_id), a
// host name under several live host.id (shared_host_name), and a host name
// that took a new host.id within 30 days while the old one is silent
// (replaced_host_id).
func NewIdentityConflicts(counts func() map[string]map[string]int) prometheus.Collector {
	desc := prometheus.NewDesc(
		"toise_identity_conflicts",
		"Identities claimed twice right now, by tenant and reason: shared_instance_id (one agent key, several machines), shared_host_id (one host.id, several agents: cloned machines held as one host), shared_host_name (one name, several live host.id), replaced_host_id (one name, a new host.id within 30 days while the old is silent). get_entity names the claimants on the host. Held by the receiver: a restart forgets them.",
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
