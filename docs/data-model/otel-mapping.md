# OpenTelemetry entity-events mapping

This document records the mapping between the
[OpenTelemetry Entity Data Model](https://opentelemetry.io/docs/specs/otel/entities/data-model/)
/ entity-events specification and the Toise schema. It is maintained per
[ADR 0015](../architecture/adr/0015-tracking-otel-entity-events-spec.md) and kept
up to date as either side changes.

## How OTel entity events reach Toise

OTel entity events are carried as **OTLP `LogRecord`s** annotated with the entity
semantic conventions. Toise ingests them at the **OTLP boundary** in
**Milestone 4** (`internal/ingest`): the boundary is the single place where the
OTel wire shape is translated into the internal Toise event model.

**Transport.** OTLP/gRPC over the logs service (`127.0.0.1:4317` by default).
Toise accepts uncompressed **and gzip-compressed** exports — gzip is the OTel SDK
default and what senhub-agent ships, so it works out of the box with no
`compression:` override required on the producer.

## Wire shape: the exact LogRecord attributes Toise reads

The ingest boundary classifies each `LogRecord` by its **`EventName`**: a record
whose EventName is `entity.state` or `entity.delete` is an **entity event**, any
other record is ignored (treated as an ordinary log). This follows the merged OTel
entity-events spec (`specification/entities/entity-events.md`, **merged 2026-06-04**),
which models entity events as Logs-Data-Model **Events** keyed by `EventName` — not
by a payload attribute. **Relationships are not separate records** — they ride
**embedded** on `entity.state` events (see below).

### Entity events (OTel entity-events convention)

The event is identified by the LogRecord **`EventName`** (`entity.state` /
`entity.delete`); the rest is carried in LogRecord attributes:

| Carrier                    | Type    | Required | Meaning                                                |
| -------------------------- | ------- | -------- | ------------------------------------------------------ |
| `EventName` (LogRecord)    | string  | yes      | `entity.state` (upsert) or `entity.delete` (soft delete) |
| `entity.type`              | string  | yes      | the entity type — **must be in Toise's type registry** |
| `entity.id`                | **map** | yes      | identifying attributes (the entity's identity); spec type `map<string,string>` |
| `entity.description`       | **map** | no       | descriptive, non-identifying attributes                |
| `entity.report.interval`   | int     | no       | heartbeat cadence in **seconds**; arms the liveness backstop (see *Entity liveness*) |
| `LogRecord.Timestamp`      | —       | yes      | becomes `event_time` (falls back to `ObservedTimestamp`, then ingest time) |

Notes:

- `entity.id` and `entity.description` are genuine OTLP **maps**
  (`AnyValue` kvlist), parsed structurally — see *AnyValue restriction* below. The
  spec types `entity.id` as `map<string,string>`; Toise's parser is more permissive
  (it accepts typed scalars) but producers should keep identity values as strings.
- The OTLP **Resource** `service.instance.id` identifies the producing agent and
  keys per-producer liveness reference counting (ADR 0019; see *Entity liveness*).
  Producers should set it on every export.
- A `schema_url` is part of the model but is **not currently read** at the OTLP
  boundary; entities ingested via OTLP carry an empty schema URL for now.

### Relationships — embedded on entity-state events (OTel standard)

Relationships are carried **embedded** in an `entity.state` event, per the merged
OTel entity-events spec (`specification/entities/entity-events.md`): an
`entity.relationships` array on the source entity, each descriptor a map naming the
**target** (the source is the emitting entity). This is the **sole on-wire
relationship form** — there is no separate relation record and no edge-attribute
channel ([ADR 0022](../architecture/adr/0022-engine-stores-facts-only.md): the
engine stores the standard's facts, nothing else).

| `entity.relationships[]` descriptor field | Type    | Required | Meaning                                             |
| ----------------------------------------- | ------- | -------- | --------------------------------------------------- |
| `relationship.type`                       | string  | yes      | the relation type — **must be in Toise's registry** |
| `entity.type`                             | string  | yes      | the **target** endpoint entity type                 |
| `entity.id`                               | **map** | yes      | the **target** endpoint identity                    |

The ingest boundary parses `entity.relationships` on each entity-state event and
translates each descriptor into the engine's first-class relation event (`from` =
the emitting entity, `to` = the descriptor target), **reconciling per source**: new
descriptors are observed, and a descriptor the source **stops listing** is
**removed by absence** — there is no explicit relation-delete on the wire. The
per-source bookkeeping is in-memory; after a restart the first re-emit
re-establishes the set, and the interval liveness backstop covers a producer that
vanishes (see *Edge liveness*).

**No edge attributes.** A relationship descriptor carries only `relationship.type` + target;
anything that wants to describe *how* two things relate becomes an **entity** (a
port is a `network.interface`, a route is a `network.route`) or rides on the
instrumentation scope (provenance) — never on the edge. See *topology as entities*
below.

**Endpoint resolution is by exact identity**, against a **live** entity by
`(type, identity)`. The descriptor's `entity.id` must be the target's current
identity. Producers should emit the endpoint `entity.state` events **before** the
entity whose state embeds the edge, but ordering is **not required**: with the
**reconciliation buffer** enabled (`--relation-buffer-ttl`, on by default in
`toise-server`), an edge whose endpoint is not yet present is **parked** and
retried as later entities arrive, and dropped with a `Warn` only if its endpoints
have not appeared within the TTL — so out-of-order delivery (OTLP guarantees no
inter-batch order) never silently loses edges. With the buffer disabled, a missing
endpoint is a retriable ingest error instead. See *Robustness backstops* below.

## Mapping table

| OTel concept                              | Toise field                                                                 |
| ----------------------------------------- | --------------------------------------------------------------------------- |
| Entity type                               | `Entity.type`                                                               |
| Entity identifying attributes             | `Entity.identity`                                                           |
| Entity descriptive attributes            | `Entity.attributes`                                                          |
| Entity `schema_url`                       | `Entity.schema_url`                                                          |
| `LogRecord` timestamp / observed timestamp | `event_time` (producer/reality)                                            |
| (ingestion)                               | `recorded_at` — set by Toise at ingest, never taken from the producer       |
| OTel `AnyValue`                           | Toise typed `Value` (scalars + `array` + `kvlist`)                          |

### AnyValue support

Toise's typed `Value` mirrors the OTel `AnyValue`: the four scalar kinds
(`string`, `int64`, `double`, `bool`) **plus** `array` (ordered list) and
`kvlist` (nested map), recursively. This follows the spec, which types
`entity.description` as an `AnyValue` that "can contain scalar values, arrays, or
nested maps". (Amended in 0.9.0 — earlier releases kept only the four scalars;
see [ADR 0004](../architecture/adr/0004-data-model-aligned-with-otel-entities.md).)

Two scopes, by contract:

- **`entity.description` carries the full AnyValue.** Arrays and nested maps are
  ingested faithfully end to end (ingest → store → projection → GraphQL/MCP). On
  read, a composite renders as compact JSON, tagged `array` / `kvlist`.
- **Identity stays scalar.** `entity.id` and relation-endpoint ids must remain
  **flat maps of scalars** (ADR 0018): exact-match identity is over scalar
  strings. A nested value in an identity map is **dropped and surfaced**, never
  hashed. Pre-flatten identity structure with dotted keys — send
  `{"server.address": "10.0.0.1", "server.port": "5432"}`, not a nested `server`.

**No silent loss:** the only values dropped now are non-scalar **identity** leaves
and unsupported leaves (e.g. `bytes`) anywhere; each is **surfaced**, not silent —
the boundary logs a `Warn` naming the dropped key (e.g. `entity.description.blob`)
so the loss is observable. The consumer never drops data quietly.

### Entity liveness — explicit delete primary, interval backstop

Liveness uses **two mechanisms, not one**:

1. **Explicit `entity.delete` is the primary signal.** When a producer knows an
   entity is gone, it emits `entity.delete` and Toise soft-deletes it. A heartbeat
   is a re-emitted `entity.state` (unchanged → `entity.unchanged`, coalesced under
   retention, ADR 0013).
2. **`entity.report.interval` is a backstop.** A producer often *misses* the clean
   delete — `kill -9`, crash, host powered off, network partition — so relying on
   the explicit delete alone accumulates zombie entities. OTel's `Interval` exists
   exactly for this ("resilient to event losses"). An entity observed with an
   `entity.report.interval` (heartbeat cadence, in **seconds**) is armed with a deadline; a
   periodic sweeper (`toise-server --liveness-sweep-interval`, default 30s) expires
   it with `entity.deleted` if it is not re-asserted within the interval. Toise
   applies the announced value **exactly, with no hidden grace**: the effective
   expiry lands in `[interval, interval + sweep-interval)`.

   **Sizing rule — the slack multiplier applies to the EFFECTIVE re-emission
   cadence, not the internal heartbeat tick.** The cadence that matters is the
   longest gap between two `entity.state` re-emissions the consumer can see —
   which, for a producer that suppresses unchanged state, is the *suppression*
   cadence, not the timer that drives it. Size
   `interval >= 3 × effective cadence`, so two consecutive missed re-emissions
   are absorbed. Getting the base wrong is not theoretical: a producer ticking
   at 60s but re-emitting unchanged state every 120s that announced
   `3 × 60 = 180s` had a real slack of ×1.5 — one missed re-emission put the
   next one at 240s and expired the whole stack mechanically (the senhub-agent
   #454 flapping incident).

Producers emit **both**: the explicit delete *and* the interval. Only entities that
carry an interval are ever expired, so the sweeper is safe to leave on.

An **`entity.report.interval` of 0 — or an absent interval — means "no cadence":**
the entity declares it sends no periodic state events, so the liveness backstop is
never armed and Toise **never expires it by Sweep** (only an explicit `entity.delete`
removes it). Toise does not distinguish an asserted `0` from an absent interval; both
read as "no cadence". This is locked by `TestConformanceIntervalZeroNeverExpires`.

#### Edge liveness — derived from endpoints (primary), per-edge TTL (optional)

An edge to a deleted node is meaningless, so edge liveness is **primarily derived
from its endpoints**: when an entity is deleted — explicitly or by expiry — Toise
**cascades `relation.removed`** for every incident edge. A producer therefore does
**not** need to track or expire edges separately: keep the endpoints alive
(heartbeat + interval) and the edges live with them; let a node die and its edges
die with it.

To retire an edge **while both endpoints stay live** (e.g. an agent stops
monitoring a still-running db), the producer simply **stops listing that
descriptor** on the source's next state event: the reconciler removes it by
absence. Because the edge rides on the source entity, a *missed* removal is covered
by the **source's own `entity.report.interval`** — when the producer vanishes, the
source expires and its incident edges cascade out. There is no separate per-edge
delete or per-edge interval; the source entity's liveness is the edge's liveness.

#### Multi-producer liveness — reference counting per speaker

Liveness is **reference-counted per speaker** (ADR 0019 and its 0.21.0
amendment): the OTLP **Resource `service.instance.id`** *and* the
**instrumentation scope** the records arrived under — one scope per collection
method, which is where this mapping already puts provenance. Toise records, per
entity, the set of speakers asserting it, each with its own interval deadline. An
entity is **live while any reference survives**; it is deleted only when the
**last** one is released — by that speaker's explicit `entity.delete` or by its
interval lapsing. So an explicit delete (or a crash) by one of several agents
observing the same entity no longer flaps it, and neither does one collection
method of one agent losing sight of something its sibling method still sees.

This needs no producer change beyond keeping `service.instance.id` on the
Resource. An observation with no producer is treated as a single anonymous
producer, and one with no scope keys on the producer alone, so single-producer
deployments behave exactly as before. (Two distinct producers both omitting
`service.instance.id` would collapse into one anonymous reference — a
misconfiguration.)

**Corollary — shared entities carry only observer-independent attributes.** Because
`entity.state` is full-state and identity is shared across producers, a shared
entity must only carry attributes that are **independent of the observer** (system
name, version, …). Anything *per-observer* ("**this** agent monitors this db") is a
distinct **`monitors` relation** per agent — never an entity attribute, which would
flap under last-writer-wins as different agents assert different values.

### Identity matching — exact (immutable Id)

Entity identity is matched **exactly** against the producer-declared Id, in line
with the OTel model where an entity's Id is **immutable** (ADR 0018, superseding
the tolerant matching of ADR 0017).

Background: phase-1 Toise matched *tolerantly* (an observation differing in at
most one identifying value was treated as the same entity that "changed identity",
ADR 0017). That conflates two cases the data cannot distinguish — "same entity,
attribute changed" vs "a different, similar entity" — and causes **silent
over-merges** (two databases on a host differing only by port; two NICs; two jobs
collapse into one). For an infrastructure source of truth that is the wrong
trade-off.

Under exact matching:

- An entity keeps its Id; descriptive attributes change → `entity.attribute_updated`
  / `state_changed` (already exact-Id matched).
- The Id changes → a *different* entity (delete-and-create from the consumer's
  view). Fuzzy "identity changed" detection is dropped; if continuity across an Id
  change is ever needed, the producer signals it explicitly.
- A single-key identity (`host.id`, the agent key) is **valid again** — no need for
  the "≥2 values / composite key" rule.

The corollary for producers: **Ids must be immutable.** A *bare* reused value is not
an identity on its own, but becomes one when paired with a discriminator stable for
the resource's lifetime — the OTel semconv `process` identity is **`process.pid` +
`process.creation.time`** (the creation time disambiguates PID reuse), so a restart
is a new process, not a mutated one, and `process.executable.name` stays descriptive.
Where no such discriminator exists the value stays descriptive: a leased IP / **network
address** is never identifying, and in particular a `db` identity must be a **stable
source identifier** (PostgreSQL `system_identifier`, MySQL `server_uuid`, or an
operator-configured logical instance name), **not** a network-derived composite like
`host:port` — the address moves under DHCP/failover/VIP, which would make the instance
look like a brand-new entity and orphan its edges. `server.address` / `server.port` /
`db.system.name` stay descriptive attributes.

*(Implemented: ADR 0017 is superseded by ADR 0018; the change engine matches
exactly and no longer emits `entity.identity_changed`, though the type is retained
in the taxonomy for replay/wire compatibility.)*

#### `network.device` identity — SNMP topology (Lot 5, frozen)

A `network.device` is **an element seen through SNMP**, whatever it is: usually a
switch, router or firewall, sometimes a server or workstation polled from outside.
The type names how the element was observed, not what it does; `senhub.device.role`
says what it does (`host` for such a machine, a role value and not the `host` entity
type). A machine that also runs an agent is therefore two entities, a `host` keyed
by its machine id and a `network.device` keyed below,
because SNMP never exposes the machine id: two observers, two identities, as the
OpenTelemetry entity model expects of observers that cannot share one.

A discovered network asset is keyed by the single identity key
**`network.device.id`**, whose value is **subtype-prefixed** and chosen by the
producer from a fixed **precedence ladder** — highest available tier wins:

| Tier | Value | Source | Why |
|------|-------|--------|-----|
| 1 | `serial:<PEN>:<n>` | ENTITY-MIB `entPhysicalSerialNum`, namespaced by the IANA PEN from `sysObjectID` | immutable hardware id, vendor-namespaced; **only when a single chassis and a PEN are present** |
| 2 | `mac:<addr>` | BRIDGE-MIB `dot1dBaseBridgeAddress`; without a bridge, the `ifPhysAddress` of the lowest-`ifIndex` interface of `ifType` 6 whose address is non-zero and globally administered | burned into the hardware, read over SNMP whatever else is enabled |
| 3 | `engine:<hex>` | `snmpEngineID` | unique when left to its default, but **configurable and copied with a configuration**: devices deployed from one template carry the same id and would merge into one |
| 4 | `name:<n>` | `sysName` | may be unset / non-unique |
| 5 | `mgmt:<ip>` | the polled management address | last resort — **mutable**, so weakest |

Identity is **anchored on facts the device states over SNMP, never on an optional
protocol**. The LLDP chassis id is not a source: an identity that depends on LLDP
re-keys the device the day LLDP is switched on, deleting and re-creating it with its
interfaces and routes, and cutting its history. The LLDP chassis MAC rides as identity
evidence (`senhub.lldp.chassis_mac`) and serves to resolve a *neighbour*, never the
polled device itself. `mgmt:<ip>` is network-derived (the `db` anti-pattern). The raw
parts (`sysName`, management IP, vendor, model) ride as **descriptive attributes**,
never as identity.

**The identity is deterministic, and stable by construction.** Every producer computes
it from the device alone, on every read, whatever it saw before: two agents polling one
device, or one agent reinstalled with no state, emit the same id byte for byte. No tier
depends on an optional protocol or on configuration the operator toggles, so turning
LLDP on or off changes nothing. A producer **may** keep the previous id when the value of
a tier changes while the device is still recognised by other unchanged evidence (a
replaced module moves the lowest physical interface MAC, the engine id and serial are
the same): that absorbs a hardware change, at the price of two producers diverging in
that rare case. A tier that becomes readable through a **producer change** (a hardware
profile that starts reading the serial) is never absorbed silently: it is a declared
migration in the release that brings it — a `same_as` from the new identity to the old
(`basis="rekey"`), then the old one retired with `entity.delete.reason=rekeyed` (see the
agent contract). A producer computes both keys from the same reads, so the migration
needs no stored history, except in the case below.

**The one exception: a value two devices claim.** Some devices share a value that
should be unique: two virtual switches from one image report the same bridge address,
while their port MACs and engine ids differ. Computed from the device alone, both get
the same id and merge into one entity. A producer that polls both can see it, and
must act on it. A value is **ambiguous** when two configured targets claim it and they
are visibly not the same device: their serials differ, their `sysName` values differ
once decoded, their lowest-`ifIndex` physical Ethernet `ifPhysAddress` values differ,
or their engine ids differ. Clones of one image often share a default `sysName` and
have no serial, so the port MAC is usually the evidence that tells them apart. One
device reachable through two management addresses keeps its serial, its name and
its port MACs, so it never makes a value ambiguous. An ambiguous value is set
aside **for both devices, at every step**: the bridge address gives way to the
lowest-`ifIndex` physical Ethernet `ifPhysAddress` (still `mac:`, as for a device
without BRIDGE-MIB), then to `engine:`, then to `name:`, each step skipped in turn
if its value is ambiguous too, or unusable (a locally administered MAC never
serves as identity). The ladder itself is unchanged. The two switches above have
locally administered port MACs (`AA-BB-CC-00-01-00`), so both fall to their engine
ids: `engine:800000090300aabbcc000100` and `engine:800000090300aabbcc000200`. Port
MACs that are globally administered would have given `mac:` ids. Two devices that
share an engine id and have no usable MAC both fall to `name:`.

- **Durable.** The producer persists the mark with its state and keeps it when one
  of the two targets leaves its configuration; otherwise the id would switch back
  and re-key the device a second time for nothing. A producer reinstalled without
  its state loses the mark: if one of the two targets has left its configuration
  in the meantime, the remaining device returns to the shared value and is re-keyed
  a second time.
- **Nothing published before it can know.** After a start, the producer withholds
  any `mac:` id of a device it has not published before until its first full cycle
  over every target has completed, so a false merge never leaves even once.
- **Migration, two cases.** When only one device ever published under the value
  (the usual case, since the second is caught before it publishes), the move is the
  declared migration above: `same_as` with `basis="rekey"`, then the old identity
  retired with `entity.delete.reason=rekeyed`. When both did, the old entity mixes two devices, and a
  `same_as` from either would hand the mixed history to it: the old identity is
  retired with `entity.delete.reason=rekeyed` and **no** `same_as`.

This is a deliberate exception to the rule above, and it departs, for this case
only, from the OpenTelemetry entity data model's requirement that independent
observers of one entity produce the same identity. The id now depends on what else
the producer sees, so two producers can disagree: one that polls both devices sets
the value aside, while one that polls only one of them keeps it. A collision between
two devices polled by **different** producers is invisible to either of them. Toise
does not resolve it; the merged entity shows it as a name that alternates between
the two devices at the producer's cadence.

**Values are opaque pass-through tokens** — Toise never parses or validates them.
There is deliberately **no standard for the serial's content**: `entPhysicalSerialNum`
is a *vendor-specific* `SnmpAdminString` (ENTITY-MIB, RFC 6933) and may be empty —
which is exactly why the ladder degrades. What is frozen is the **wrapping** (the
prefix + the canonicalization below), not the content; observer-independence comes
from *same OID, same device, same bytes*, not from a value format (the same is true
of `host.id`, `db.instance.id`, etc.). Two `serial:` identity-*scope* hazards are
handled by the top two tiers — neither is a format question:

- **Cross-vendor uniqueness.** Serials are unique *per vendor*, not globally, so the
  serial tier is **vendor-namespaced**: `serial:<PEN>:<n>`, where `<PEN>` is the IANA
  Private Enterprise Number — the segment after `1.3.6.1.4.1.` in `sysObjectID`. The
  serial tier fires **only when a PEN is readable**; otherwise it drops to `mac:`,
  a hardware address and globally unique, then to `engine:`.
- **Stacked-device scope.** The logical `network.device` is an **SNMP management
  entity**. A stack — detected as **more than one `entPhysicalClass=3` chassis row**
  in `entPhysicalTable` — is keyed by its stack-wide bridge address, else its
  stack-wide `engine:<engineID>`, **not** a per-member serial (a designated master
  would flip at failover and break immutability). A stack's bridge address may follow
  the master on some platforms; a producer keeps the previous id across a failover, as for any change of a tier's value. The physical members surface later as sub-components (entPhysical
  inventory) and/or a `member` relation, never as the head node.

**Canonicalization is the producer's responsibility** — Toise matches the id string
byte-for-byte and never normalizes, so two agents must render identically:

| Prefix | Canonical form |
|--------|----------------|
| `mac:` | IEEE RA form: uppercase hex, hyphen-separated octets (`00-1A-2B-3C-4D-5E`), as the agent contract requires for every MAC |
| `engine:` | lowercase hex, no separator |
| `serial:` / `name:` | `TrimSpace`, case preserved (they are identifiers) |
| `mgmt:` | `net.IP.String()` form (IPv4 no leading zeros; IPv6 RFC 5952 lowercased) |

**Resolve to the canonical id before emitting edges.** Because the agent reads each
polled device's interface MAC table (`ifPhysAddress`), an FDB/ARP/route endpoint
that belongs to a known device is emitted pointing at that device's *canonical* id
(`serial:…`), not at a raw `mac:…`/`mgmt:…`. Provisional `mac:<addr>` / `mgmt:<ip>`
ids are the **unresolved exception**. This keeps Lot 5 fully exact and minimizes
identity-promotion churn (a provisional→canonical promotion is a delete+create, with
edges re-pointed and the stale node expiring by cascade + interval).

**Topology as entities (ADR 0022).** Because the embedded relationship model carries
**no edge attributes**, anything an edge would have described is promoted to an
entity so edges stay bare. The network topology vocabulary (entirely Toise's — OTel
standardizes no network entities, only `network.*` span/metric attributes) is:

| Entity | Identity | Descriptive attributes | Attached by |
| --- | --- | --- | --- |
| `network.device` | `{network.device.id}` (precedence ladder below) | `sys.name`, `mgmt.ip`, `senhub.device.role`, … | — (an element seen through SNMP, machines included) |
| `network.interface` (a port) | `{network.device.id, network.interface.name}` | `oper_state` (state key), `speed`, … | `has_interface` (device→interface) |
| `network.route` | `{network.device.id, route.destination, next_hop.ip}` (destination as canonical CIDR) | `metric`, `route.protocol`, the egress `network.interface.name` | `has_route` (device→route) |

**Divergence from semantic-conventions#4369 (open).** That proposal identifies an
interface by a `network.interface.id` shared across observers, and an observer that
cannot obtain one does not report the interface. Toise identifies an interface by
its owner plus its name: `{host.id, network.interface.name}` on a host,
`{network.device.id, network.interface.name}` on a polled device. Host agents and
SNMP pollers read the name and the owner, and neither has a shared inventory to take
an id from; specification#5361 proposes this kind of owner-scoped identity. If #4369
settles on a shared id, Toise will carry it as a descriptive attribute; changing the
identity keys would be a schema version change.

**The next hop is part of a route's identity and is not repeated as an attribute.**
RFC 2096 indexes `ipCidrRouteEntry` on the next hop and makes the interface an
ordinary column, and without it a host with two uplinks has two `0.0.0.0/0` entries
differing only by gateway: they collapse into one entity whose next hop oscillates at
poll cadence, which reads downstream as a real topology change. A route on a host is
keyed the same way with its `host.id`. The producer contract is normative on both and
states the full reasoning.

Physical adjacency is a **bare `connected_to`** (interface↔interface). Device-level
adjacency (the former `adjacent_to` with `local_port`/`remote_port`) becomes a
**derived** read-side view (a surcouche) over the port `connected_to` edges, not a
stored fact. Likewise `routes_via` (device→device) is superseded by the
`network.route` + `has_route` model, and `forwards_to` (FDB) by `connected_to` to
the learned port. **Provenance** (which collection method observed a fact) rides on
the **instrumentation scope** (one scope per source, e.g. `senhub-agent/snmp-lldp`,
`.../snmp-route`), never on the entity or edge.

`network.address` (and `bound_to` interface↔address, `next_hop_via` route→address) is
**deferred**: until it lands, a route's next hop rides as the scalar `next_hop.ip`
attribute and interface addresses stay descriptive. The **conformance fixture
demonstrates the model** (port + route entities, `has_interface`/`has_route`/bare
`connected_to`).

**`network.address` identity — globally-unique addresses only.** Its identity is the
IP, so it MUST be globally unique. **Host-local / non-routable addresses are not
identities** and must never be emitted as a (shared) `network.address` entity: the
same value exists independently on every host, so a single node would falsely link
unrelated entities across machines — most visibly the **Docker default bridge gateway
`172.17.0.1`** (identical on every Docker host), and likewise loopback (`127.0.0.0/8`,
`::1`), wildcard (`0.0.0.0`, `::`), and link-local (`169.254.0.0/16`, `fe80::/10`).
This is the same network-derived-identity anti-pattern rejected for `db` and
`service.listener` (ADR 0018). If such an address must be recorded at all, keep it as a
**host-scoped descriptive attribute**, never a shared entity. (Consumers that overlay
inferred links — e.g. the `graph-viz` example — skip these ranges for the same reason.)

**Descriptive-attribute key casing.** Identity keys are fixed by the registry; for
**descriptive** attributes the convention is **dotted, lowercase** (`sys.name`,
`mgmt.ip` — not `sys_name`). Toise does **not** validate descriptive keys (only
entity/relation *types* are registered), so this is a cross-producer convention, not
a rejection — but producers should follow it for consistency. **Exception — state
keys:** the change engine recognizes a fixed set whose exact spellings it matches
(`oper_state`, `admin_state`, `status`, `replication.role`, `read_only`; note the
underscore forms). Emit the exact string for the change to classify as
`entity.state_changed` — a dotted variant such as `oper.state` is treated as an
ordinary descriptive attribute and the state change is lost.

**Remote endpoints known only by MAC.** `connected_to` requires **two
`network.interface` entities with exact identity** `{network.device.id,
network.interface.name}`. When a neighbor is known only by a MAC (FDB/ARP, some LLDP
remotes) and cannot be resolved to a `(device, network.interface.name)`, **do not fabricate
a phantom port** — that would violate exact identity. Resolve the MAC→device via the
producer's inventory before emitting the edge (as the identity ladder already
requires).

**The unresolved MAC now has a home, and it is not a port.** Rather than omitting the
observation or inventing an address subtype for it, emit a **`network.neighbor`**:
identity `{host.id, mac}` where `host.id` is the **observing** host, linked to the
observing interface by `neighbor_of`, and joined to a port or a host later by a
weighted `same_as` belief — never by a merge. The prohibition above is unchanged for
`connected_to`, which still requires two interfaces of exact identity; what changed is
that refusing to fabricate a port no longer means throwing the observation away. The
producer contract specifies the type, its lifecycle (no retraction by absence) and the
filters.

**Cadence:** poll topology **slower than metrics** (≈5–15 min); set
`entity.report.interval` to ≈**3× the topology cadence** (not the metric cadence) or
the liveness sweeper reaps devices between polls. Emit a **full snapshot per cycle**,
batched into as few OTLP exports as the size cap allows (each export is one
durable append); **no sampling** — a sampled snapshot drops edges, see below.

**One export is capped** at `otlp_max_recv_bytes`, which defaults to gRPC's
4 MiB. Past it the export is refused **whole**, with `ResourceExhausted` to the
producer — nothing is silent, but nothing partial lands either. A 5,000-host
inventory is around 10 MB, so at that scale "one export" is not reachable
(#351). Raise the cap deliberately — one export is buffered in memory per
in-flight request — or split the snapshot.

**Splitting is safe, and the rule is exact.** An entity *omitted* from an export
is **not** deleted: absence removes nothing at the entity level, and an omitted
entity expires only if no producer reasserts it within its declared
`entity.report.interval`. What absence removes is **edges**, and only for an
entity the export *does* re-emit: the `entity.relationships` array is the sole
on-wire relationship form, and removal is by absence on re-emit. So:

- split **between** entities, never **within** one — every entity you re-emit
  must carry its **complete** relationship array, or you delete the edges you
  left out;
- land every part within the shortest `entity.report.interval` in the batch, or
  the parts you have not sent yet expire while you are sending. The committed conformance fixture carries the
`serial:`/`mac:` switches with their **`network.interface` ports** and a bare
**`connected_to`** edge (the topology-as-entities model).

*(A weighted multi-source identity model — evidence + `same_as` edges with
`confidence` + a derived canonical view — is the additive Phase-2 path for sources
that cannot converge on one exact id; see ADR 0020 (draft). Lot 5 ships exact /
producer-resolved and needs none of it.)*

### Type registry — types must be known

`entity.type` and each embedded relationship descriptor's `relationship.type` are
validated against Toise's **type registry**; an unregistered type is **rejected** at
the boundary. The registry is:

- **entities:** `host`, `process`, `network.interface`, `network.address`,
  `network.route`, `service.listener`, and the producer vocabulary
  `service.instance`, `db`, `network.device`, `network.endpoint`, `compute.vm`,
  `container`;
- **relations:** `runs_on`, `has_interface`, `has_route`, `bound_to`,
  `next_hop_via`, `listens_on`, `connected_to`, and the producer vocabulary
  `monitors` and `depends_on`, plus `same_as` (each with declared endpoint types
  and a structural flag);
- **`same_as` — producer-asserted identity belief (ADR 0020).** Any entity type
  either side; edge attributes `confidence` (0–1) and `basis` (e.g. `hyperv-kvp`,
  `serial_match`). Non-structural and **no failure impact** — it is not a
  dependency, so it never enters a blast radius. The producer states evidence it
  can justify; it never merges the entities. The canonical collapse over
  high-confidence `same_as` edges is a deferred read-time overlay (ADR 0020 Lot B);
  until then the edges accumulate and are queryable as-is. Per ADR 0022 Toise
  stores the asserted `confidence`/`basis` as-is and does not police their values.
- **legacy relations** `routes_via`, `forwards_to`, `adjacent_to` remain registered
  (so the boundary still accepts them) but are **superseded and not to be emitted** —
  use `network.route` + `has_route` + `next_hop_via`, and port-to-port
  `connected_to`, respectively.

`runs_on` is the foundational producer edge — `service.instance`, `compute.vm`,
and `container` each `--runs_on--> host`, as well as the existing
`process --runs_on--> host`. Endpoint-type pairings are **advisory** (not
runtime-enforced), so `monitors` may target a host, db, network.device,
compute.vm, or container. A host's own routing table is modeled the same way as a device's:
a `network.route` keyed `{host's network.device.id-equivalent…}` — in practice
host-sourced routing stays deferred with the host↔network.device *identity* twin
(§6b). Resolve each device endpoint to its canonical id where known (else
provisional `mac:`/`mgmt:`). Further monitored-system types (e.g. those discovered
by later collection lots) are added to the registry when introduced — the vocabulary
is the explicit coordination point with a producer (see `senhub-agent-contract.md`).

### Robustness backstops (the "no silent loss" principle)

A graph that aims to be an infrastructure source of truth must not lose or merge
data **silently**, and must not assume fragile invariants (event ordering, a
reliably-delivered delete). The agreed backstops, some implemented and some
planned:

| Concern | Decision | Status |
| ------- | -------- | ------ |
| Entity collisions | exact-Id matching (no fuzzy merge) | **done** (ADR 0018) |
| Missed entity deletes | explicit `entity.delete` + `entity.report.interval` TTL backstop | **done** |
| Edge liveness | derived from endpoints (cascade `relation.removed`) + removal-by-absence on the source's state | **done** |
| Out-of-order edges | reconciliation buffer (park & flush, opt-in) | **done** |
| Nested values | explicit `Warn` on drop (never silent) | **done** |
| Multi-producer liveness | per-producer reference counting (keyed by Resource `service.instance.id`) | **done** (ADR 0019) |
| Event identification | by LogRecord `EventName` (`entity.state`/`entity.delete`), per the merged spec — no payload attribute, no scope flag | **done** |

### Timestamps

OTel supplies the producer-side time via the `LogRecord` timestamp (or observed
timestamp), which becomes Toise's **`event_time`**. Toise always stamps
**`recorded_at`** itself at ingestion — it is never derived from the producer.
The two-timestamp model is described in
[ADR 0005](../architecture/adr/0005-bi-temporal-event-model.md).

## Schema versioning and spec churn

The Toise **`schema_version` (`"1.0"`) is independent of the OTel spec version.**
When the OTel entity-events spec changes, the change is absorbed by a
**migration layer at the ingest boundary** rather than by mutating the internal
model. This concentrates all spec-churn handling in one place and keeps stored
history and the projections built on it insulated from upstream version changes.

The OTel entity-events specification is **experimental** and still evolving. Its
shape can change between releases in ways that affect the wire contract Toise
consumes. Toise tracks the spec actively and pins its OTel dependencies; see
[ADR 0015](../architecture/adr/0015-tracking-otel-entity-events-spec.md) for the
tracking policy.

## Producers and the reference producer

A producer-side issue tracking entity-event emission in **senhub-agent** is open
at [senhub-io/senhub-agent#185](https://github.com/senhub-io/senhub-agent/issues/185).
Until that lands, **Milestone 4 uses a synthetic OpenTelemetry SDK Go client as
the reference producer**, exercising the OTLP ingest boundary against
spec-conformant entity events.
