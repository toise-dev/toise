package model

import "testing"

// TestSemconvEntityTypesAreRegistered pins that every semconv v1.45.0 entity type with an identity is registered.
func TestSemconvEntityTypesAreRegistered(t *testing.T) {
	for _, row := range semconvEntityRows {
		if !IsKnownEntityType(row.typ) {
			t.Errorf("entity type %q should be registered", row.typ)
		}
	}
}

// TestSemconvTypesWithoutIdentityStayClosed pins that semconv entity types without an identity attribute (or deferred/deprecated) stay out of the registry.
func TestSemconvTypesWithoutIdentityStayClosed(t *testing.T) {
	excluded := []string{
		"aws.eks",
		"browser",
		"cloud",
		"device",
		"faas",
		"heroku",
		"otel.scope",
		"os",
	}
	for _, typ := range excluded {
		if IsKnownEntityType(typ) {
			t.Errorf("entity type %q should not be registered", typ)
		}
	}
}

// TestSemconvDisplayNames pins the display key of each semconv entity type, or its documented absence.
func TestSemconvDisplayNames(t *testing.T) {
	const val = "readable-name"
	for _, row := range semconvEntityRows {
		if row.displayKey == "-" {
			reason, declared := DisplayNameAbsentReason(row.typ)
			if !declared {
				t.Errorf("entity type %q should have a declared absent-reason", row.typ)
				continue
			}
			if reason == "" {
				t.Errorf("entity type %q has declared absent-reason but it is empty", row.typ)
			}
			continue
		}
		var identity []KeyValue
		var attributes []KeyValue
		if containsKey(row.identity, row.displayKey) {
			identity = append(identity, kv(row.displayKey, val))
		} else {
			attributes = append(attributes, kv(row.displayKey, val))
		}
		e := Entity{Type: row.typ, Identity: identity, Attributes: attributes}
		if got := DisplayName(e); got != val {
			t.Errorf("entity type %q: DisplayName = %q, want %q", row.typ, got, val)
		}
	}
}

// TestSemconvRelations pins the semconv-derived relation types and their impact flow.
func TestSemconvRelations(t *testing.T) {
	partOf, ok := RelationDef("part_of")
	if !ok {
		t.Fatalf("relation type part_of should be registered")
	}
	if partOf.From != "service.instance" || partOf.To != "service" {
		t.Errorf("part_of endpoints = (%q, %q), want (service.instance, service)", partOf.From, partOf.To)
	}
	if !partOf.Structural {
		t.Errorf("part_of should be structural")
	}
	if partOf.Impact != ImpactNone {
		t.Errorf("part_of impact = %v, want ImpactNone", partOf.Impact)
	}

	sched, ok := RelationDef("scheduled_on")
	if !ok {
		t.Fatalf("relation type scheduled_on should be registered")
	}
	if sched.From != "pod" || sched.To != "k8s.node" {
		t.Errorf("scheduled_on endpoints = (%q, %q), want (pod, k8s.node)", sched.From, sched.To)
	}
	if !sched.Structural {
		t.Errorf("scheduled_on should be structural")
	}
	if sched.Impact != ImpactToFrom {
		t.Errorf("scheduled_on impact = %v, want ImpactToFrom", sched.Impact)
	}
}

func containsKey(identity, key string) bool {
	for _, part := range splitComma(identity) {
		if part == key {
			return true
		}
	}
	return false
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			seg := s[start:i]
			// trim spaces
			for len(seg) > 0 && seg[0] == ' ' {
				seg = seg[1:]
			}
			for len(seg) > 0 && seg[len(seg)-1] == ' ' {
				seg = seg[:len(seg)-1]
			}
			if seg != "" {
				out = append(out, seg)
			}
			start = i + 1
		}
	}
	return out
}

type semconvRow struct {
	typ        string
	identity   string
	displayKey string
}

var semconvEntityRows = []semconvRow{
	{"app", "app.build_id", "-"},
	{"aws.ecs.task", "aws.ecs.task.arn", "-"},
	{"aws.ecs.cluster", "aws.ecs.cluster.arn", "-"},
	{"aws.ecs.container", "aws.ecs.container.arn", "-"},
	{"browser.document", "browser.document.url.full", "browser.document.url.full"},
	{"cicd.pipeline", "cicd.pipeline.name", "cicd.pipeline.name"},
	{"cicd.pipeline.run", "cicd.pipeline.run.id", "-"},
	{"cicd.worker", "cicd.worker.id", "cicd.worker.name"},
	{"cloudfoundry.system", "cloudfoundry.system.id", "-"},
	{"cloudfoundry.system.instance", "cloudfoundry.system.instance.id", "-"},
	{"cloudfoundry.app", "cloudfoundry.app.id", "cloudfoundry.app.name"},
	{"cloudfoundry.space", "cloudfoundry.space.id", "cloudfoundry.space.name"},
	{"cloudfoundry.org", "cloudfoundry.org.id", "cloudfoundry.org.name"},
	{"cloudfoundry.process", "cloudfoundry.process.id", "-"},
	{"container.image", "container.image.id", "container.image.name"},
	{"container.runtime", "container.runtime.name, container.runtime.version", "container.runtime.name"},
	{"deployment", "deployment.environment.name", "deployment.environment.name"},
	{"gcp.apphub.application", "gcp.apphub.application.container, gcp.apphub.application.location, gcp.apphub.application.id", "-"},
	{"gcp.apphub.service", "gcp.apphub.service.id", "-"},
	{"gcp.apphub.workload", "gcp.apphub.workload.id", "-"},
	{"gcp.cloud_run.job.task", "gcp.cloud_run.job.execution, gcp.cloud_run.job.task_index", "-"},
	{"gcp.gce.instance", "gcp.gce.instance.name", "gcp.gce.instance.name"},
	{"gcp.gce.instance_group_manager", "gcp.gce.instance_group_manager.name, gcp.gce.instance_group_manager.zone, gcp.gce.instance_group_manager.region", "gcp.gce.instance_group_manager.name"},
	{"host.cpu", "host.cpu.vendor.id, host.cpu.family, host.cpu.model.id", "host.cpu.model.name"},
	{"k8s.cluster", "k8s.cluster.uid", "k8s.cluster.name"},
	{"k8s.node.system_container", "k8s.node.system_container.name", "k8s.node.system_container.name"},
	{"k8s.namespace", "k8s.namespace.name", "k8s.namespace.name"},
	{"k8s.container", "k8s.container.name", "k8s.container.name"},
	{"k8s.replicaset", "k8s.replicaset.uid", "k8s.replicaset.name"},
	{"k8s.deployment", "k8s.deployment.uid", "k8s.deployment.name"},
	{"k8s.statefulset", "k8s.statefulset.uid", "k8s.statefulset.name"},
	{"k8s.daemonset", "k8s.daemonset.uid", "k8s.daemonset.name"},
	{"k8s.job", "k8s.job.uid", "k8s.job.name"},
	{"k8s.cronjob", "k8s.cronjob.uid", "k8s.cronjob.name"},
	{"k8s.replicationcontroller", "k8s.replicationcontroller.uid", "k8s.replicationcontroller.name"},
	{"k8s.hpa", "k8s.hpa.uid", "k8s.hpa.name"},
	{"k8s.resourcequota", "k8s.resourcequota.uid", "k8s.resourcequota.name"},
	{"k8s.service", "k8s.service.uid", "k8s.service.name"},
	{"k8s.persistentvolume", "k8s.persistentvolume.uid", "k8s.persistentvolume.name"},
	{"k8s.persistentvolumeclaim", "k8s.persistentvolumeclaim.uid", "k8s.persistentvolumeclaim.name"},
	{"openshift.clusterquota", "openshift.clusterquota.uid", "openshift.clusterquota.name"},
	{"process.runtime", "process.runtime.name, process.runtime.version", "process.runtime.name"},
	{"process.executable", "process.executable.build_id.htlhash", "process.executable.name"},
	{"service", "service.name", "service.name"},
	{"service.namespace", "service.namespace", "service.namespace"},
	{"telemetry.sdk", "telemetry.sdk.name, telemetry.sdk.language", "telemetry.sdk.name"},
	{"telemetry.distro", "telemetry.distro.name", "telemetry.distro.name"},
	{"vcs.repository", "vcs.repository.url.full", "vcs.repository.name"},
	{"vcs.ref", "vcs.ref.head.revision", "vcs.ref.head.name"},
	{"webengine", "webengine.name", "webengine.name"},
}
