package model

import (
	"fmt"
	"sort"
	"strings"
)

// semconvIdentityKeys is the identity key set of each entity type the
// OpenTelemetry semantic conventions define, as listed in
// docs/data-model/otel-semconv-types.md. Keys are sorted.
var semconvIdentityKeys = map[string][]string{
	"app":                            {"app.build_id"},
	"aws.ecs.task":                   {"aws.ecs.task.arn"},
	"aws.ecs.cluster":                {"aws.ecs.cluster.arn"},
	"aws.ecs.container":              {"aws.ecs.container.arn"},
	"browser.document":               {"browser.document.url.full"},
	"cicd.pipeline":                  {"cicd.pipeline.name"},
	"cicd.pipeline.run":              {"cicd.pipeline.run.id"},
	"cicd.worker":                    {"cicd.worker.id"},
	"cloudfoundry.system":            {"cloudfoundry.system.id"},
	"cloudfoundry.system.instance":   {"cloudfoundry.system.instance.id"},
	"cloudfoundry.app":               {"cloudfoundry.app.id"},
	"cloudfoundry.space":             {"cloudfoundry.space.id"},
	"cloudfoundry.org":               {"cloudfoundry.org.id"},
	"cloudfoundry.process":           {"cloudfoundry.process.id"},
	"container.image":                {"container.image.id"},
	"container.runtime":              {"container.runtime.name", "container.runtime.version"},
	"deployment":                     {"deployment.environment.name"},
	"gcp.apphub.application":         {"gcp.apphub.application.container", "gcp.apphub.application.id", "gcp.apphub.application.location"},
	"gcp.apphub.service":             {"gcp.apphub.service.id"},
	"gcp.apphub.workload":            {"gcp.apphub.workload.id"},
	"gcp.cloud_run.job.task":         {"gcp.cloud_run.job.execution", "gcp.cloud_run.job.task_index"},
	"gcp.gce.instance":               {"gcp.gce.instance.name"},
	"gcp.gce.instance_group_manager": {"gcp.gce.instance_group_manager.name", "gcp.gce.instance_group_manager.region", "gcp.gce.instance_group_manager.zone"},
	"host.cpu":                       {"host.cpu.family", "host.cpu.model.id", "host.cpu.vendor.id"},
	"k8s.cluster":                    {"k8s.cluster.uid"},
	"k8s.node.system_container":      {"k8s.node.system_container.name"},
	"k8s.namespace":                  {"k8s.namespace.name"},
	"k8s.container":                  {"k8s.container.name"},
	"k8s.replicaset":                 {"k8s.replicaset.uid"},
	"k8s.deployment":                 {"k8s.deployment.uid"},
	"k8s.statefulset":                {"k8s.statefulset.uid"},
	"k8s.daemonset":                  {"k8s.daemonset.uid"},
	"k8s.job":                        {"k8s.job.uid"},
	"k8s.cronjob":                    {"k8s.cronjob.uid"},
	"k8s.replicationcontroller":      {"k8s.replicationcontroller.uid"},
	"k8s.hpa":                        {"k8s.hpa.uid"},
	"k8s.resourcequota":              {"k8s.resourcequota.uid"},
	"k8s.service":                    {"k8s.service.uid"},
	"k8s.persistentvolume":           {"k8s.persistentvolume.uid"},
	"k8s.persistentvolumeclaim":      {"k8s.persistentvolumeclaim.uid"},
	"openshift.clusterquota":         {"openshift.clusterquota.uid"},
	"process.runtime":                {"process.runtime.name", "process.runtime.version"},
	"process.executable":             {"process.executable.build_id.htlhash"},
	"service":                        {"service.name"},
	"service.namespace":              {"service.namespace"},
	"telemetry.sdk":                  {"telemetry.sdk.language", "telemetry.sdk.name"},
	"telemetry.distro":               {"telemetry.distro.name"},
	"vcs.repository":                 {"vcs.repository.url.full"},
	"vcs.ref":                        {"vcs.ref.head.revision"},
	"webengine":                      {"webengine.name"},
}

// SemconvIdentityKeys returns the declared identity keys of a semconv entity
// type, sorted, and whether the type is one of them.
func SemconvIdentityKeys(entityType string) ([]string, bool) {
	keys, ok := semconvIdentityKeys[entityType]
	return append([]string(nil), keys...), ok
}

// CheckIdentityKeys refuses an identity whose key set is not exactly the one
// declared for a semconv entity type. Other types are not checked.
func CheckIdentityKeys(entityType string, identity []KeyValue) error {
	want, ok := semconvIdentityKeys[entityType]
	if !ok {
		return nil
	}
	got := make([]string, len(identity))
	for i, kv := range identity {
		got[i] = kv.Key
	}
	sort.Strings(got)
	if strings.Join(got, "\x00") == strings.Join(want, "\x00") {
		return nil
	}
	return fmt.Errorf("%w: %s identity must be exactly {%s}, got {%s}", ErrIdentityKeys, entityType, strings.Join(want, ", "), strings.Join(got, ", "))
}

// semconvTypesWithoutIdentity are the convention-defined types that cannot be
// keyed (or are deprecated), and so stay unregistered.
var semconvTypesWithoutIdentity = map[string]struct{}{
	"aws.eks": {}, "browser": {}, "cloud": {}, "device": {}, "faas": {}, "heroku": {}, "otel.scope": {},
}

// CheckRelationEndpoints refuses a part_of or scheduled_on whose endpoint types
// are not the ones the entity-events specification declares. Other relation
// types are not checked.
func CheckRelationEndpoints(relType, fromType, toType string) error {
	var wantFrom, wantTo string
	switch relType {
	case RelPartOf:
		wantFrom, wantTo = TypeServiceInstance, "service"
	case RelScheduledOn:
		wantFrom, wantTo = TypePod, "k8s.node"
	default:
		return nil
	}
	if StoredType(fromType) == wantFrom && StoredType(toType) == wantTo {
		return nil
	}
	return fmt.Errorf("%w: %s runs from %s to %s, got %s to %s", ErrRelationEndpoints, relType,
		PublicType(wantFrom), PublicType(wantTo), PublicType(fromType), PublicType(toType))
}
