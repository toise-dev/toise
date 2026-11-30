package metrics

import "github.com/prometheus/client_golang/prometheus"

// NewContestedDisplayNames exposes, per tenant, how many live entities have
// had their display name take a value again after a different one within
// their own liveness window.
func NewContestedDisplayNames(counts func() map[string]int) prometheus.Collector {
	desc := prometheus.NewDesc(
		"toise_entities_display_name_contested",
		"Live entities whose display name took a value again after a different one within their own liveness window, by tenant: two real resources resolving to one identity, each producer rewriting it in turn. get_entity names the alternating values.",
		[]string{"tenant"}, nil,
	)
	return &contestedDisplayNames{desc: desc, counts: counts}
}

type contestedDisplayNames struct {
	desc   *prometheus.Desc
	counts func() map[string]int
}

func (c *contestedDisplayNames) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
}

func (c *contestedDisplayNames) Collect(ch chan<- prometheus.Metric) {
	if c.counts == nil {
		return
	}
	for tenant, n := range c.counts() {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(n), tenant)
	}
}
