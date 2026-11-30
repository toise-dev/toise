package metrics

import "github.com/prometheus/client_golang/prometheus"

// frozenArtifactTypes and reservedArtifactTypes mirror the allowed and
// reserved artifact.type values from the host.software row of the agent
// contract.
var frozenArtifactTypes = map[string]bool{"deb": true, "rpm": true, "msi": true, "exe": true}

var reservedArtifactTypes = []string{"snap", "flatpak", "winget"}

func isReservedArtifactType(v string) bool {
	for _, r := range reservedArtifactTypes {
		if v == r {
			return true
		}
	}
	return false
}

// NewArtifactTypes exposes, per tenant, how many installed packages carry an
// artifact.type outside the frozen set. The values are inventory written by
// producers, so none becomes a label: reserved values each get theirs and
// everything else is folded into other.
func NewArtifactTypes(counts func() map[string]map[string]int) prometheus.Collector {
	entitiesDesc := prometheus.NewDesc(
		"toise_host_software_entities",
		"Live host.software entities, by tenant: the population the artifact.type check looks at, so a zero outside-list count can be told apart from a tenant with no software collected.",
		[]string{"tenant"}, nil,
	)
	outsideDesc := prometheus.NewDesc(
		"toise_host_software_artifact_type_outside_list",
		"Live host.software entities whose artifact.type is outside the frozen set (deb, rpm, msi, exe), by tenant. The reserved values snap, flatpak and winget are counted each on its own; every other value, missing or not a string included, is counted as other. The engine stores such values as sent, so a producer error stays in the graph silently; this is where it shows. No raw value is a label: values are producer-controlled and the cardinality would follow them.",
		[]string{"artifact_type", "tenant"}, nil,
	)
	return &artifactTypes{entitiesDesc: entitiesDesc, outsideDesc: outsideDesc, counts: counts}
}

type artifactTypes struct {
	entitiesDesc *prometheus.Desc
	outsideDesc  *prometheus.Desc
	counts       func() map[string]map[string]int
}

func (a *artifactTypes) Describe(ch chan<- *prometheus.Desc) {
	ch <- a.entitiesDesc
	ch <- a.outsideDesc
}

func (a *artifactTypes) Collect(ch chan<- prometheus.Metric) {
	if a.counts == nil {
		return
	}
	for tenant, byType := range a.counts() {
		total := 0
		other := 0
		for value, n := range byType {
			total += n
			if !frozenArtifactTypes[value] && !isReservedArtifactType(value) {
				other += n
			}
		}
		ch <- prometheus.MustNewConstMetric(a.entitiesDesc, prometheus.GaugeValue, float64(total), tenant)
		for _, reserved := range reservedArtifactTypes {
			ch <- prometheus.MustNewConstMetric(a.outsideDesc, prometheus.GaugeValue, float64(byType[reserved]), reserved, tenant)
		}
		ch <- prometheus.MustNewConstMetric(a.outsideDesc, prometheus.GaugeValue, float64(other), "other", tenant)
	}
}
