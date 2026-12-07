# Where key names come from

Toise uses three kinds of names. **Upstream** names are published by the
OpenTelemetry semantic conventions. **Proposed upstream** names are taken from
an OpenTelemetry proposal that is not published yet; Toise adopts them so that
producers do not have to rename twice. **Toise** names are specific to Toise
and carry the `toise.` prefix, so that they can never collide with a name
OpenTelemetry defines later.

## Names renamed in 0.27.0

Before 0.27.0 these keys carried no namespace. Toise 0.27.0 and later accept
both spellings from producers, answer with the new one, and accept both in
filters. Stored history and identity fingerprints do not change: an entity sent
with the new spelling is the same entity as before.

| Applies to | Before 0.27.0 | From 0.27.0 | Kind | Reference |
| --- | --- | --- | --- | --- |
| `network.interface` | `oper_state` | `network.interface.operational_state` | proposed upstream | SIG interface model, semantic-conventions#4367 |
| `network.interface` | `admin_state` | `network.interface.admin_state` | proposed upstream | SIG interface model, semantic-conventions#4367 |
| `network.interface` | `mtu` | `network.interface.mtu` | proposed upstream | semantic-conventions#4369 |
| `network.interface` | `speed` | `network.interface.bandwidth` | proposed upstream | SIG interface model, semantic-conventions#4367 |
| `network.interface` | `mac` | `network.interface.physical_address` | proposed upstream | SIG interface model, semantic-conventions#4367 |
| `network.interface` | `duplex` | `toise.duplex` | Toise | — |
| `network.neighbor` (identity) | `mac` | `toise.mac` | Toise | — |
| `compute.vm` (identity) | `vmid` | `toise.vmid` | Toise | — |
| `network.device` | `sys.name` | `toise.sys.name` | Toise | — |
| `same_as`, `resolves_to` | `confidence` | `toise.relationship.confidence` | Toise | — |
| `same_as`, `resolves_to` | `basis` | `toise.relationship.basis` | Toise | — |
| entity type | `pod` | `k8s.pod` | upstream | semantic conventions v1.45.0 |

The values do not change. In particular `network.interface.operational_state`
keeps Toise's frozen set (`up`, `down`, `testing`, `unknown`, `dormant`,
`not_present`, `lower_layer_down`).

**Known divergence.** The OpenTelemetry proposal spells two of these values
`notPresent` and `lowerLayerDown`. Toise keeps `not_present` and
`lower_layer_down` until the specification is stable, and will align them then,
in a release that says so.

`describe_schema` returns this table as `key_aliases`.

**Metrics keep the stored names.** Prometheus labels that carry a type or a
key (`toise_entities`, `toise_discarded_relations_total`, the ingest counters,
and the others) use the stored spelling: a pod is counted as `pod`. Dashboards
and alert rules keep working across the upgrade, and nothing in a metric
changes name.
