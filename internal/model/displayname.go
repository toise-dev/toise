package model

import "strings"

// displayNameKeys names, per entity type, the attributes that hold what a human
// calls the thing, in order of preference. A key may be an identifying one: an
// entity identified by its own name still has a name to show.
//
// Every type in the registry must appear here, in displayNameComposed, or in
// displayNameNone — a type that is in none of the three is an omission, not a
// decision, and TestEveryRegisteredTypeDecidesOnADisplayName fails on it.
//
// These keys are for RENDERING ONLY. A display name drifts — a host is renamed
// while its host.id does not — so nothing may key, join, or match on one.
var displayNameKeys = map[string][]string{
	TypeHost:            {"host.name"},
	TypeContainer:       {"container.name", "compose.service"},
	TypeServiceInstance: {"service.name"},
	// The full supervisor name is already what a human calls the unit —
	// nginx.service, Spooler — so it is the display name as well as the
	// identifying half. Nothing else would read better.
	TypeHostService: {"host.service.name"},
	// The package name is what an operator types; the identifying handle
	// (name:arch, NEVRA, registry key) is not meant to be read.
	TypeHostSoftware: {"artifact.name"},
	// A node's identity is its UID, which reads like nothing. k8s.node.name is
	// the cluster-role attribute carrying the readable name, and it is the only
	// thing an operator would ever type.
	TypeK8sNode: {"k8s.node.name"},
	// sys.name first: it is what an SNMP poll actually returns (sysName from the
	// MIB), measured present on 12 of 14 devices on the bench. The other two keys
	// are guesses that no producer has ever emitted — kept only because an
	// operator-set name would be more authoritative than the polled one.
	TypeNetworkDevice: {"network.device.name", "device.name", "sys.name"},
	// network.interface.name is the semconv spelling producers are migrating to;
	// interface.name is what the graph still holds for everything observed
	// before they did.
	TypeNetworkInterface: {"network.interface.name", "interface.name"},
	// A listener's identity is an endpoint carrying a host uuid. The name of the
	// process behind it is the readable part, when the producer observed one.
	TypeServiceListener: {"process.executable.name", "process.name"},
	TypeProcess:         {"process.name", "process.executable.name"},
	TypePod:             {"k8s.pod.name"},
	TypeComputeVM:       {"vm.name", "host.name"},
	TypeNetworkRoute:    {"route.destination"},
	// The address is what a human says for it. Rendering an identifying value is
	// already what network.endpoint does when it composes "127.0.0.1:5432" out of
	// its own identity keys, and LabelName drops the duplicate so a label does not
	// read "network.address 10.0.0.5 network.address=10.0.0.5".
	TypeNetworkAddress: {"network.address"},
	// An ARM id reads like nothing: a human says "vm-lna-01", not
	// "/subscriptions/<guid>/resourcegroups/rg/providers/...". azure.resource.name
	// is the descriptive attribute the discovery producer emits for exactly that
	// (verified in its own contract, not assumed), and it is the only key here
	// rather than a precedence list because no producer emits a second one.
	TypeCloudResource: {"azure.resource.name"},

	"cicd.pipeline":                  {"cicd.pipeline.name"},
	"cicd.worker":                    {"cicd.worker.name"},
	"cloudfoundry.app":               {"cloudfoundry.app.name"},
	"cloudfoundry.space":             {"cloudfoundry.space.name"},
	"cloudfoundry.org":               {"cloudfoundry.org.name"},
	"container.image":                {"container.image.name"},
	"container.runtime":              {"container.runtime.name"},
	"gcp.gce.instance":               {"gcp.gce.instance.name"},
	"gcp.gce.instance_group_manager": {"gcp.gce.instance_group_manager.name"},
	"host.cpu":                       {"host.cpu.model.name"},
	"k8s.cluster":                    {"k8s.cluster.name"},
	"k8s.node.system_container":      {"k8s.node.system_container.name"},
	"k8s.namespace":                  {"k8s.namespace.name"},
	"k8s.container":                  {"k8s.container.name"},
	"k8s.replicaset":                 {"k8s.replicaset.name"},
	"k8s.deployment":                 {"k8s.deployment.name"},
	"k8s.statefulset":                {"k8s.statefulset.name"},
	"k8s.daemonset":                  {"k8s.daemonset.name"},
	"k8s.job":                        {"k8s.job.name"},
	"k8s.cronjob":                    {"k8s.cronjob.name"},
	"k8s.replicationcontroller":      {"k8s.replicationcontroller.name"},
	"k8s.hpa":                        {"k8s.hpa.name"},
	"k8s.resourcequota":              {"k8s.resourcequota.name"},
	"k8s.service":                    {"k8s.service.name"},
	"k8s.persistentvolume":           {"k8s.persistentvolume.name"},
	"k8s.persistentvolumeclaim":      {"k8s.persistentvolumeclaim.name"},
	"openshift.clusterquota":         {"openshift.clusterquota.name"},
	"process.runtime":                {"process.runtime.name"},
	"process.executable":             {"process.executable.name"},
	"service":                        {"service.name"},
	"telemetry.sdk":                  {"telemetry.sdk.name"},
	"telemetry.distro":               {"telemetry.distro.name"},
	"vcs.repository":                 {"vcs.repository.name"},
	"vcs.ref":                        {"vcs.ref.head.name"},
	"webengine":                      {"webengine.name"},
	"deployment":                     {"deployment.environment.name"},
	"service.namespace":              {"service.namespace"},
	"browser.document":               {"browser.document.url.full"},
}

// displayNameNone holds the types that deliberately have no display name, with
// the reason. Being in this map is a decision; being in none of the three maps
// is an omission, which is the distinction the registry test enforces.
var displayNameNone = map[string]string{
	// An assigned, opaque identifier (ADR 0034): "swarm:<network-id>" names the
	// segment no better than its identity already does, unlike an IP address,
	// which a human reads fluently. No producer emits one yet, so there is no
	// observed attribute to compose from either. Revisit with real segments.
	TypeNetworkSegment: "its id is an assigned opaque value and no producer emits a name",

	"app":                          "the convention defines no readable name; its identity is an opaque id",
	"aws.ecs.task":                 "the convention defines no readable name; its identity is an opaque id",
	"aws.ecs.cluster":              "the convention defines no readable name; its identity is an opaque id",
	"aws.ecs.container":            "the convention defines no readable name; its identity is an opaque id",
	"cicd.pipeline.run":            "the convention defines no readable name; its identity is an opaque id",
	"cloudfoundry.system":          "the convention defines no readable name; its identity is an opaque id",
	"cloudfoundry.system.instance": "the convention defines no readable name; its identity is an opaque id",
	"cloudfoundry.process":         "the convention defines no readable name; its identity is an opaque id",
	"gcp.apphub.application":       "the convention defines no readable name; its identity is an opaque id",
	"gcp.apphub.service":           "the convention defines no readable name; its identity is an opaque id",
	"gcp.apphub.workload":          "the convention defines no readable name; its identity is an opaque id",
	"gcp.cloud_run.job.task":       "the convention defines no readable name; its identity is an opaque id",
}

// DisplayNameAbsentReason reports why a type deliberately has no display name,
// and whether that is the case at all. Being in displayNameNone is a decision;
// being in none of the three maps is an omission, and the two must not look
// alike to a consumer either — keeping the reason inside the binary preserved
// the distinction for whoever reads the source and lost it for everyone else,
// which is the half that matters (#408). A consumer that cannot tell a declared
// absence from a missing name writes a fallback for a type we chose not to name.
func DisplayNameAbsentReason(entityType string) (reason string, declared bool) {
	reason, declared = displayNameNone[entityType]
	return reason, declared
}

// DisplayName returns what a human calls an entity — "web01", "ping-probe",
// "10.0.0.5:5432" — or "" when nothing observed on it reads better than its
// identity.
//
// It is the value to render as-is. It is never a key: a rename moves it and
// leaves IdentityHash alone, which is the whole reason the two are separate.
//
// Some types have no single attribute holding their name and must have one
// composed. Doing that here rather than in each consumer is the point: every
// consumer needs a readable name, so every consumer would otherwise write its
// own cascade, with its own order and its own edge cases, and two products
// would show the same thing under two names.
func DisplayName(e Entity) string {
	if compose, ok := displayNameComposed[e.Type]; ok {
		if s := compose(e); s != "" {
			return s
		}
	}
	for _, key := range displayNameKeys[e.Type] {
		if s := attrValue(e, key); s != "" {
			return s
		}
	}
	return ""
}

// LabelName is DisplayName minus what a label would duplicate: a label prints
// the identifying attributes right after the name, so an entity identified by
// its own name would otherwise read "host web-server-1 host.name=web-server-1".
func LabelName(e Entity) string {
	name := DisplayName(e)
	if name == "" {
		return ""
	}
	for _, kv := range e.Identity {
		if kv.Value.Display() == name {
			return ""
		}
	}
	return name
}

// displayNameComposed holds the types whose readable name is built from several
// attributes rather than read from one.
var displayNameComposed = map[string]func(Entity) string{
	TypeNetworkEndpoint: endpointName,
	TypeDatabase:        databaseName,
	TypeNetworkNeighbor: neighborName,
}

// neighborName renders a neighbor as its MAC, which is the identifying half a
// human reads it by. The observed addresses are deliberately not used: there can
// be several, the set changes as leases move, and a name that changes shape with
// the data is worse than a name that is always the same kind of thing. The
// addresses are one attribute away for anyone who wants them.
func neighborName(e Entity) string {
	return attrValue(e, "mac")
}

// endpointName renders an endpoint as address:port, bracketing an IPv6 literal
// so the port stays legible — "[2a01:db8::1]:443" rather than an address with a
// trailing colon-number that reads as one more group.
func endpointName(e Entity) string {
	addr := attrValue(e, "server.address")
	if addr == "" {
		return ""
	}
	if strings.Contains(addr, ":") && !strings.HasPrefix(addr, "[") {
		addr = "[" + addr + "]"
	}
	if port := attrValue(e, "server.port"); port != "" {
		return addr + ":" + port
	}
	return addr
}

// databaseName renders a database as "postgresql@10.0.0.5:5432". Its identity is
// db.instance.id, which the contract defines as a stable source identifier — a
// PostgreSQL system_identifier or a MySQL server_uuid — correct as a key and
// unreadable as a name, so the name is composed from the descriptive attributes
// the contract already requires. That it moves when a VIP moves is not an
// objection: a display name drifts by definition, which is why it is not a key.
func databaseName(e Entity) string {
	system := attrValue(e, "db.system.name")
	if system == "" {
		return ""
	}
	addr := attrValue(e, "server.address")
	if addr == "" {
		return system
	}
	if strings.Contains(addr, ":") && !strings.HasPrefix(addr, "[") {
		addr = "[" + addr + "]"
	}
	if port := attrValue(e, "server.port"); port != "" {
		return system + "@" + addr + ":" + port
	}
	return system + "@" + addr
}

// attrValue reads a key from either attribute list. Identity is searched first:
// a key that identifies an entity is the more authoritative of the two when a
// producer sends both.
func attrValue(e Entity, key string) string {
	for _, kv := range e.Identity {
		if kv.Key == key {
			return kv.Value.Display()
		}
	}
	for _, kv := range e.Attributes {
		if kv.Key == key {
			return kv.Value.Display()
		}
	}
	return ""
}
