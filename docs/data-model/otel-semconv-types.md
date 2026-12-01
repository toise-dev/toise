# OpenTelemetry semantic-conventions entity types

Toise registers every entity type that OpenTelemetry semantic conventions v1.45.0 define with
an identity, so a producer following the conventions is accepted as is. Identity, display name
and stability come from the conventions; Toise adds nothing to them.

Types the conventions define **without** an identity attribute (`aws.eks`, `browser`, `cloud`,
`device`, `faas`, `heroku`) cannot be keyed and stay closed, as does the deprecated `otel.scope`.
`os` is not registered yet: Toise carries `os.*` as attributes of `host`.

`k8s.pod` is the convention name of the type Toise has long called `pod`: both names are
accepted, answers use `k8s.pod`. `host`, `process`, `container`, `service.instance` and
`k8s.node` are the same in both vocabularies.

Two relations from the entity-events specification are registered:

| Relation | From | To | Impact |
| --- | --- | --- | --- |
| `part_of` | `service.instance` | `service` | none: an instance failing does not take the service down |
| `scheduled_on` | `k8s.pod` | `k8s.node` | the node failing takes the pod down |

## Entity types

| Type | Identity | Display name | Stability |
| --- | --- | --- | --- |
| `app` | `{app.build_id}` | none | development |
| `aws.ecs.task` | `{aws.ecs.task.arn}` | none | development |
| `aws.ecs.cluster` | `{aws.ecs.cluster.arn}` | none | development |
| `aws.ecs.container` | `{aws.ecs.container.arn}` | none | development |
| `browser.document` | `{browser.document.url.full}` | `browser.document.url.full` | development |
| `cicd.pipeline` | `{cicd.pipeline.name}` | `cicd.pipeline.name` | release candidate |
| `cicd.pipeline.run` | `{cicd.pipeline.run.id}` | none | release candidate |
| `cicd.worker` | `{cicd.worker.id}` | `cicd.worker.name` | release candidate |
| `cloudfoundry.system` | `{cloudfoundry.system.id}` | none | development |
| `cloudfoundry.system.instance` | `{cloudfoundry.system.instance.id}` | none | development |
| `cloudfoundry.app` | `{cloudfoundry.app.id}` | `cloudfoundry.app.name` | development |
| `cloudfoundry.space` | `{cloudfoundry.space.id}` | `cloudfoundry.space.name` | development |
| `cloudfoundry.org` | `{cloudfoundry.org.id}` | `cloudfoundry.org.name` | development |
| `cloudfoundry.process` | `{cloudfoundry.process.id}` | none | development |
| `container.image` | `{container.image.id}` | `container.image.name` | development |
| `container.runtime` | `{container.runtime.name, container.runtime.version}` | `container.runtime.name` | development |
| `deployment` | `{deployment.environment.name}` | `deployment.environment.name` | development |
| `gcp.apphub.application` | `{gcp.apphub.application.container, gcp.apphub.application.location, gcp.apphub.application.id}` | none | development |
| `gcp.apphub.service` | `{gcp.apphub.service.id}` | none | development |
| `gcp.apphub.workload` | `{gcp.apphub.workload.id}` | none | development |
| `gcp.cloud_run.job.task` | `{gcp.cloud_run.job.execution, gcp.cloud_run.job.task_index}` | none | development |
| `gcp.gce.instance` | `{gcp.gce.instance.name}` | `gcp.gce.instance.name` | development |
| `gcp.gce.instance_group_manager` | `{gcp.gce.instance_group_manager.name, gcp.gce.instance_group_manager.zone, gcp.gce.instance_group_manager.region}` | `gcp.gce.instance_group_manager.name` | development |
| `host.cpu` | `{host.cpu.vendor.id, host.cpu.family, host.cpu.model.id}` | `host.cpu.model.name` | development |
| `k8s.cluster` | `{k8s.cluster.uid}` | `k8s.cluster.name` | development |
| `k8s.node.system_container` | `{k8s.node.system_container.name}` | `k8s.node.system_container.name` | development |
| `k8s.namespace` | `{k8s.namespace.name}` | `k8s.namespace.name` | development |
| `k8s.container` | `{k8s.container.name}` | `k8s.container.name` | development |
| `k8s.replicaset` | `{k8s.replicaset.uid}` | `k8s.replicaset.name` | development |
| `k8s.deployment` | `{k8s.deployment.uid}` | `k8s.deployment.name` | development |
| `k8s.statefulset` | `{k8s.statefulset.uid}` | `k8s.statefulset.name` | development |
| `k8s.daemonset` | `{k8s.daemonset.uid}` | `k8s.daemonset.name` | development |
| `k8s.job` | `{k8s.job.uid}` | `k8s.job.name` | development |
| `k8s.cronjob` | `{k8s.cronjob.uid}` | `k8s.cronjob.name` | development |
| `k8s.replicationcontroller` | `{k8s.replicationcontroller.uid}` | `k8s.replicationcontroller.name` | development |
| `k8s.hpa` | `{k8s.hpa.uid}` | `k8s.hpa.name` | development |
| `k8s.resourcequota` | `{k8s.resourcequota.uid}` | `k8s.resourcequota.name` | development |
| `k8s.service` | `{k8s.service.uid}` | `k8s.service.name` | development |
| `k8s.persistentvolume` | `{k8s.persistentvolume.uid}` | `k8s.persistentvolume.name` | development |
| `k8s.persistentvolumeclaim` | `{k8s.persistentvolumeclaim.uid}` | `k8s.persistentvolumeclaim.name` | development |
| `openshift.clusterquota` | `{openshift.clusterquota.uid}` | `openshift.clusterquota.name` | development |
| `process.runtime` | `{process.runtime.name, process.runtime.version}` | `process.runtime.name` | development |
| `process.executable` | `{process.executable.build_id.htlhash}` | `process.executable.name` | development |
| `service` | `{service.name}` | `service.name` | stable |
| `service.namespace` | `{service.namespace}` | `service.namespace` | stable |
| `telemetry.sdk` | `{telemetry.sdk.name, telemetry.sdk.language}` | `telemetry.sdk.name` | stable |
| `telemetry.distro` | `{telemetry.distro.name}` | `telemetry.distro.name` | stable |
| `vcs.repository` | `{vcs.repository.url.full}` | `vcs.repository.name` | release candidate |
| `vcs.ref` | `{vcs.ref.head.revision}` | `vcs.ref.head.name` | development |
| `webengine` | `{webengine.name}` | `webengine.name` | development |
