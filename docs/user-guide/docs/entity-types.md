# Entity and relation types

Toise accepts the entity and relation types listed on this page and refuses the
others, so a producer written in any language knows what to send. The list
comes from the server's built-in registry; a Go producer gets the same names as
constants from `pkg/emit/wire`.

To accept types outside the registry, set
[`accept_unknown_types`](configuration.md) on the server. Records are still
validated for shape, and `toise_ingest_unknown_type_records_total` counts them
per tenant.

Identity is matched byte for byte: every key and every value counts, and
nothing is normalised (see [Data model](data-model.md#two-identities-not-one)).
Everything else an entity carries is descriptive and can change without
creating a new entity.

## Entity types

These types are defined by Toise. The identity column is the `entity.id` map, with
keys spelled as Toise answers them. Where a key was renamed in 0.27.0, the old
spelling is still accepted from producers.

| Type | Identity (`entity.id`) | What it is |
|------|------------------------|------------|
| `host` | `{host.id}` | A machine, keyed by its SMBIOS UUID on Linux or its `MachineGuid` on Windows, written as a lowercase hyphenated UUID. |
| `process` | `{process.pid, process.creation.time}` | A running process. A recycled PID is a different process. |
| `network.interface` | `{host.id, network.interface.name}` or `{network.device.id, network.interface.name}` | A host NIC or a device port, named within its owner. |
| `network.address` | `{network.address}` | A globally unique IP address. Loopback, link-local and other host-local addresses are never emitted as a shared address. |
| `network.route` | `{host.id, route.destination, next_hop.ip}` or `{network.device.id, route.destination, next_hop.ip}` | One routing-table entry, destination as canonical CIDR. |
| `network.device` | `{network.device.id}` | A switch, router or other discovered network asset. The id carries a prefix (`serial:`, `mac:`, `engine:`, `name:`, `mgmt:`) chosen by precedence. |
| `network.endpoint` | `{server.address, server.port, network.transport}`, plus `host.id` for host-local addresses | A remote endpoint a producer saw itself connect to. Toise resolves it to the listener or host behind it when it holds them. |
| `network.segment` | `{network.segment.id}` | A broadcast and reachability domain, such as a Docker Swarm overlay (`swarm:<network-id>`). |
| `network.neighbor` | `{host.id, toise.mac}` or `{network.device.id, toise.mac}` | A link-layer neighbor seen on one of the observer's interfaces and not yet resolved to a known entity. Producers may still send `mac`. |
| `service.listener` | `{service.endpoint}` | A listening socket. |
| `service.instance` | `{service.instance.id}` | A running service: the producer itself, or a service it observes. |
| `host.service` | `{host.id, host.service.name}` | A unit the system supervisor manages (a systemd unit, a Windows service), with its full name: `nginx.service` and `nginx.socket` are two units. |
| `host.software` | `{host.id, artifact.type, senhub.software.id}` | One package installed on one host. `artifact.type` is `deb`, `rpm`, `msi` or `exe`; an upgrade changes `artifact.version` on the same entity. |
| `db` | `{db.instance.id}` | A database instance, keyed by an id the engine reports and keeps across restarts, never by a network address. |
| `compute.vm` | `{host.id, toise.vmid}` | A virtual machine seen from its hypervisor: the hypervisor's `host.id` and its VM id. The in-guest view is a separate `host`. Producers may still send `vmid`. |
| `container` | `{container.id}` | An OCI or Docker container. |
| `pod` | not frozen yet | A Kubernetes pod. Answers name it `k8s.pod`, and producers may send either name. Its identity is not frozen yet. |
| `k8s.node` | `{k8s.node.uid}` | The cluster's view of a machine: taints, labels, capacity, conditions. Joined to its `host` by `same_as`. |
| `cloud.resource` | `{azure.resource.id}` | A resource as the cloud control plane holds it, keyed by its ARM id in lower case. |

Several views of one machine (`host`, `compute.vm`, `k8s.node`,
`cloud.resource`) stay separate entities. A producer that knows two of them are
the same machine says so with a `same_as` relation, and readers see them
collapsed; nothing is merged in storage.

### OpenTelemetry semantic-convention types

Toise also accepts the entity types the OpenTelemetry semantic conventions
v1.45.0 define with an identity. A producer that follows the conventions sends
them unchanged. The identity must be exactly the key set below: a missing key or
an extra one is refused.

| Type | Identity (`entity.id`) |
|------|------------------------|
| `app` | `{app.build_id}` |
| `aws.ecs.task` | `{aws.ecs.task.arn}` |
| `aws.ecs.cluster` | `{aws.ecs.cluster.arn}` |
| `aws.ecs.container` | `{aws.ecs.container.arn}` |
| `browser.document` | `{browser.document.url.full}` |
| `cicd.pipeline` | `{cicd.pipeline.name}` |
| `cicd.pipeline.run` | `{cicd.pipeline.run.id}` |
| `cicd.worker` | `{cicd.worker.id}` |
| `cloudfoundry.system` | `{cloudfoundry.system.id}` |
| `cloudfoundry.system.instance` | `{cloudfoundry.system.instance.id}` |
| `cloudfoundry.app` | `{cloudfoundry.app.id}` |
| `cloudfoundry.space` | `{cloudfoundry.space.id}` |
| `cloudfoundry.org` | `{cloudfoundry.org.id}` |
| `cloudfoundry.process` | `{cloudfoundry.process.id}` |
| `container.image` | `{container.image.id}` |
| `container.runtime` | `{container.runtime.name, container.runtime.version}` |
| `deployment` | `{deployment.environment.name}` |
| `gcp.apphub.application` | `{gcp.apphub.application.container, gcp.apphub.application.id, gcp.apphub.application.location}` |
| `gcp.apphub.service` | `{gcp.apphub.service.id}` |
| `gcp.apphub.workload` | `{gcp.apphub.workload.id}` |
| `gcp.cloud_run.job.task` | `{gcp.cloud_run.job.execution, gcp.cloud_run.job.task_index}` |
| `gcp.gce.instance` | `{gcp.gce.instance.name}` |
| `gcp.gce.instance_group_manager` | `{gcp.gce.instance_group_manager.name, gcp.gce.instance_group_manager.region, gcp.gce.instance_group_manager.zone}` |
| `host.cpu` | `{host.cpu.family, host.cpu.model.id, host.cpu.vendor.id}` |
| `k8s.cluster` | `{k8s.cluster.uid}` |
| `k8s.node.system_container` | `{k8s.node.system_container.name}` |
| `k8s.namespace` | `{k8s.namespace.name}` |
| `k8s.container` | `{k8s.container.name}` |
| `k8s.replicaset` | `{k8s.replicaset.uid}` |
| `k8s.deployment` | `{k8s.deployment.uid}` |
| `k8s.statefulset` | `{k8s.statefulset.uid}` |
| `k8s.daemonset` | `{k8s.daemonset.uid}` |
| `k8s.job` | `{k8s.job.uid}` |
| `k8s.cronjob` | `{k8s.cronjob.uid}` |
| `k8s.replicationcontroller` | `{k8s.replicationcontroller.uid}` |
| `k8s.hpa` | `{k8s.hpa.uid}` |
| `k8s.resourcequota` | `{k8s.resourcequota.uid}` |
| `k8s.service` | `{k8s.service.uid}` |
| `k8s.persistentvolume` | `{k8s.persistentvolume.uid}` |
| `k8s.persistentvolumeclaim` | `{k8s.persistentvolumeclaim.uid}` |
| `openshift.clusterquota` | `{openshift.clusterquota.uid}` |
| `process.runtime` | `{process.runtime.name, process.runtime.version}` |
| `process.executable` | `{process.executable.build_id.htlhash}` |
| `service` | `{service.name}` |
| `service.namespace` | `{service.namespace}` |
| `telemetry.sdk` | `{telemetry.sdk.language, telemetry.sdk.name}` |
| `telemetry.distro` | `{telemetry.distro.name}` |
| `vcs.repository` | `{vcs.repository.url.full}` |
| `vcs.ref` | `{vcs.ref.head.revision}` |
| `webengine` | `{webengine.name}` |

## Relation types

A relation is carried in the `entity.relationships` array of its source entity
(see [Ingestion](ingestion.md)). The source and target types below are the usual
pairing; Toise does not enforce them, so a relation may join other registered
types. The impact column is what `impact_of` ([MCP](querying/mcp.md)) and `impact`
([GraphQL](querying/graphql.md)) follow when something fails.

| Type | Usual source → target | Impact direction | Notes |
|------|-----------------------|-----------------------|-------|
| `runs_on` | `process` → `host` | target failing impacts the source | Also from `service.instance`, `compute.vm`, `container` (to its `pod` when there is one) and `pod`. |
| `has_interface` | `host` → `network.interface` | source failing impacts the target | Also from a `network.device`. |
| `bound_to` | `network.address` → `network.interface` | target failing impacts the source | |
| `listens_on` | `service.listener` → `network.interface` | target failing impacts the source | |
| `has_route` | `network.device` → `network.route` | source failing impacts the target | Also from a `host`. |
| `next_hop_via` | `network.route` → `network.address` | target failing impacts the source | |
| `connected_to` | `network.interface` → `network.interface` | both sides | A link-layer adjacency between two ports. |
| `aggregated_into` | `network.interface` → `network.interface` | none | A port that is a member of an aggregate (LAG, port-channel). One member failing does not take the aggregate down. |
| `neighbor_of` | `network.neighbor` → `network.interface` | none | The interface that observed the neighbor. |
| `resolves_to` | `network.neighbor` → `network.interface` | none | The interface that owns the neighbor's MAC. Carries `confidence` and `basis`. |
| `depends_on` | `service.instance` → `network.endpoint` | target failing impacts the source | An outbound connection the producer observed. |
| `monitors` | `service.instance` → any | none | Watching something is not depending on it. |
| `attached_to` | `container` → `network.segment` | target failing impacts the source | |
| `has_segment` | `service.instance` → `network.segment` | source failing impacts the target | The cluster that declares the segment. |
| `installed_on` | `host.software` → `host` | target failing impacts the source | |
| `part_of` | `service.instance` → `service` | none | |
| `scheduled_on` | `pod` → `k8s.node` | target failing impacts the source | |
| `same_as` | any → any | none | Two entities are the same real thing. Carries `confidence` (0 to 1) and `basis`; readers collapse the pair at read time. Not reported as a structural change. |

Every relation except `same_as` and `resolves_to` is structural: its
appearance or disappearance is a change worth alerting on.

`routes_via`, `forwards_to` and `adjacent_to` are still accepted from older
producers and are deprecated: send `network.route` with `has_route` and
`next_hop_via`, and `connected_to` between ports, instead. They will be removed
in 1.0.

## Asking a running server

`describe_schema` (MCP) lists the types an instance actually holds, with counts,
and `describe_type` gives the identity and attribute keys observed for one type.
See [MCP for AI assistants](querying/mcp.md).
