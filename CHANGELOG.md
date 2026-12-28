# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed

- **Reads of one past instant share one rebuilt graph.** Every request with
  `asOf` replayed the whole event log, so listing a past graph page by page
  replayed it once per page. Requests for the same instant of the same log now
  share one replay, and the last graph is kept for at most one minute. It
  counts within the existing bound on past graphs and gives its place up as
  soon as a request needs it, but until then it holds about as much memory as a
  live graph of that size. An event recorded in that minute with an earlier
  event time appears once the minute is over; an instant less than a minute
  old is never shared.

### Fixed

- **Records refused for their tenant now leave a line in the server log.** An
  export whose every producer named a tenant that is not accepted was refused
  without a trace on the server, so entities could be lost for days unseen.
  The first refusal of a tenant name logs a warning with the number of records
  the export lost, then at most one line per ten minutes, per name and per
  reason. The received name is cleaned and cut to 64 characters, and no token
  or record content is logged. Clients receive the same answers as before.
- **An internal failure while rebuilding a past graph is logged.** The server
  log has the cause and the stack; the client gets a fixed message.

## [0.34.0] - 2026-12-23

### Added

- **`producers` in GraphQL names each agent's version and entity.** A row
  gave a producer's identifier and when it last spoke, but not which agent
  build it ran or where to find its entity. `version` is the `service.version`
  of the producer's own `service.instance` entity (the one whose
  `service.instance.id` equals `producer`), and `entityFingerprint` is that
  entity's handle. Both are null when the graph holds no such entity, and
  `version` alone is null when the entity carries none. Nothing is read at
  ingestion: the link is resolved at query time.
- **`graphScope.retention` in GraphQL.** The scope block gave the horizon
  retention had already pruned to (`oldestAnswerable`) but not the bound the
  operator configured, so a client could not tell a tenant kept for thirty
  days from one kept without limit. `retention` is that bound as a Go
  duration such as `"720h"`, resolved per tenant exactly as pruning does
  (including after a config reload), and null when no bound is set.
- **`Entity.telemetryKeys` in GraphQL.** The keys that locate an entity's
  metrics and logs (`host.id`, `service.instance.id`, ...) were only
  available from the MCP `telemetry_keys` tool. The field returns the same
  keys and the same guidance, computed by the same code now shared in
  `internal/telemetrykeys`, with `metricLabel` giving the underscore
  spelling Prometheus-family backends use (`host_name`, not `host.name`).
  Unlike the MCP tool it reads the live graph: an `asOf` query does not
  replay the past for this field.
- **`Entity.hostClaim` in GraphQL.** A host whose identity is claimed twice
  (several agents on one `host.id`, several `host.id` values under one name,
  or a `host.id` that replaced another) now carries the same block MCP
  `get_entity` returns as `host_claim`, from one shared implementation. Its
  `coverage` says when the log could not name every agent. Toise reports the
  conflict and merges nothing. Null on every other entity and on a host
  without conflict. On an `asOf` query it answers from today's view, which
  the field's description states.
- **The clone check survives a restart and reaches every replica.** The
  conflicts `shared_host_id` and `shared_instance_id` (the gauge
  `toise_identity_conflicts`, the `host_claim` block of `get_entity`) were
  held only by the node that received the exports. They are now also
  rebuilt from the event log, on the 30 minutes before its newest event:
  an agent's own host is the host its own `service.instance` runs on,
  and the agent is heard by the heartbeats of that instance, which name
  their producer (ADR 0037). The log is read at start-up whether or not a
  snapshot exists, since snapshots carry no producer. Live ingestion
  still wins on the node that has something to say. An agent
  whose own instance has no `runs_on` edge to a host is counted as
  `indeterminate_producers`, never as a conflict; an agent that never
  describes its own instance is not seen by this check.
  `producer_claims_truncated` says when more producers spoke than the
  rebuild tracks, and `host_claim` carries a `coverage` sentence when the
  log does not cover the whole
  window or holds events with no producer (retention, events written
  before 0.33.0).

### Fixed

- **A restart no longer pushes a liveness deadline a full interval back.**
  On restore, every stored deadline was raised to `now + interval`,
  including deadlines still in the future, and again at every restart: with
  a long declared interval (24 h is common for link-layer neighbor tables),
  a restart inside each interval kept an entity that no producer asserts
  anymore alive indefinitely, and replicas restarted at different times held
  different graphs. A deadline that lapsed during the downtime is still
  raised to one interval after the restart, so a long outage does not
  mass-delete entities of producers that have not re-exported yet. A
  deadline still in the future is now extended by at most the smaller of the
  interval and 5 minutes per restart, enough for a producer to re-export.
- **GraphQL `asOf` reads name who asserted a thing then, not today.**
  `assertedBy`, `collectedBy` and `provenance` on `Entity`, and
  `assertedBy` and `collectedBy` on `Relation`, answered from the live
  table under `asOf`: a false attribution. They now read the producers
  whose latest event falls within the 15 minutes before the instant, from
  the event log, as the MCP tools already did (ADR 0037). `Entity.resolution`
  is null under `asOf`, since a declared interval cannot be rebuilt for the
  past. On a past read `Relation.collectedBy` lists the scopes recorded on
  the edge's own events, not those of its source entity.

- **Reading the event log no longer reloads the graph snapshot per event.**
  The projection snapshot is one multi-megabyte value next to the events. Once
  it sat in a table of its own, typically after a clean stop, every event
  lookup read and decompressed all of it: about 2.5 ms per event instead of
  2 microseconds, measured on 12,000 entities. `asOf` reads, entity history
  and change reads could take minutes or time out. Lookups are now bounded to
  the event range. No change to the stored format.

- **Concurrent past-instant reads no longer exhaust memory.** Only the
  rebuild of a past graph was bounded, not the graphs a request then kept
  until its answer: four clients asking for four instants each added 1.5 GB
  on a 12,000 entity log. The graphs held at once are now bounded across the
  process, to four or half the CPUs if that is more, and a request holds its
  share until it ends. Requests for a single instant still run side by side;
  past the bound they wait within their own time budget. A GraphQL operation
  asking for more than four distinct instants is refused before any work,
  `graphScope(asOf:)` included. A GraphQL query sent over a WebSocket is now
  under the same request timeout as one sent over HTTP; subscriptions are
  not. A past read that gets no turn or cannot finish in time returns an
  error naming the instant and what to do, instead of the generic timeout. A
  request abandoned by its client frees its share at once, over GraphQL and
  MCP.

## [0.33.1] - 2026-12-22

### Added

- **`Entity.displayNameAbsentReason` in GraphQL.** Some types deliberately
  have no readable name (an opaque id is their only identity). The field
  carries that declared reason, and is null for every other type, so a
  client can tell a decision from missing data and say why instead of
  printing the raw identity. MCP already returned it in `describe_type`.
- **A changed attribute now shows the value it had before.** Each entity
  attribute or state change returned by `recent_changes` / `recentChanges`
  carries `changed_values` / `changedValues`, and each entry of
  `entities_changed` in `graph_diff` / `graphDiff` carries the value before the
  window's first change next to the value at its end. The earlier value is
  computed from the event log at read time: no storage format change, no
  migration. `before` is null when the key did not exist then, but only if
  `before_known` (`beforeKnown`) is true; it is false when the earlier state
  is no longer in the log (retention, or too far back), and `before` then says
  nothing about whether the key existed. `after` is null when the key was
  removed. Cost: one index read per returned change, bounded by the page
  limit.
- **`graph_diff` can be restricted to the neighborhood of one entity.** New
  `around` (an identity fingerprint, an inline `type:key=value` identity, or an
  id) and `depth` (1 to 4, default 2) on `graph_diff` and `graphDiff` keep only
  what changed around that entity, so a fleet-wide churn such as link-layer
  neighbors on a network tenant can no longer crowd the relevant changes out of
  the 200-per-list limit. The neighborhood is taken in the live graph now, over
  relations of any type in both directions, plus the other ends of relations
  that changed in the window (links removed and neighbors deleted in the window
  stay visible). An entity that was not linked within `depth` at any point the
  live graph or the window shows is not included. Totals, limits and
  truncation then describe the neighborhood only, and the answer echoes the
  resolved entity, the depth and the neighborhood size. An `around` that is not
  in the live graph is an error.
- **`path` in GraphQL.** The shortest route between two entities, the same
  walk as the MCP `find_path` tool: relations in either direction, an
  observed network endpoint reached but not crossed, a strong `same_as` alias
  crossed as a hop and a weak one not. When the target is out of reach within
  `maxHops` (1 to 10), `reachable` is false and `convergences` lists the
  terminal entities both ends reach: an answer, not an error. `from` and `to`
  take a fingerprint, an inline identity or an id; `relationType` and `asOf`
  are optional.

### Fixed

- **`recentChanges` and `recent_changes` name both ends of a relation whose
  endpoint the graph has forgotten.** Relation endpoints were resolved
  against the live graph only, so an entity created and deleted, then
  dropped from memory, left `fromFingerprint` or `toFingerprint` empty even
  when its own event was in the same answer. They now resolve first from the
  entity events of the returned page, as `graphDiff` already did from its
  window, and fall back to the graph.

## [0.33.0] - 2026-12-21

### Added

- **Change counts per time step, in GraphQL (`changeCounts`) and MCP
  (`change_counts`).** One pass over the window returns, per bucket of
  `step` (at least 1m, at most 1000 buckets), the entities created,
  deleted, changed and recreated and the relations added, removed and
  changed, with window totals, the deletions split by `delete_source`, and
  optionally the same totals per instrumentation scope. `entitiesRecreated`
  counts creations whose identity was deleted earlier in the window: a
  producer deleting and re-creating the same thing. Events are bucketed by
  event time, the producer's observation instant, like `graphDiff`; `covered`
  says when retention cut the window. A changes histogram or a per-producer
  churn alert no longer has to page `recentChanges` and re-read every event.
- **Text search over the live graph.** GraphQL `searchEntities` and MCP
  `search_entities` expose the same function: a bounded, ranked,
  case-insensitive match of free text against the display names, identity
  values and identity fingerprint prefixes of the tenant's live entities.
  - Live graph only, and deliberately no as-of variant: a past-instant
    search would replay the whole event log per keystroke; this is one
    linear in-memory pass over the live entities.
  - Text is 2 to 128 characters, first/limit is 1 to 50 (default 20);
    results are ranked exact before prefix before substring, and
    matchedOn/matched_on names the field that matched.
  - Descriptive attributes are not searched: `find_entities` remains the
    tool for exact attribute filters and type enumeration, and
    `describe_schema` for type names.
- **An annotation can name the person it is written for.** Behind a portal
  relay that holds one static token, every annotation was authored by the
  relay's token, so the audit trail could not say who wrote it. A token listed
  in the new `delegating_tokens` (`TOISE_DELEGATING_TOKENS`, which must also be
  in a list that authenticates it) may send `Toise-On-Behalf-Of: <user>`; the
  annotation author becomes that user on GraphQL and MCP, and the audit record
  gains `on_behalf_of` next to the unchanged `actor`. The header is refused with
  403 from any caller that is not a delegating token, and with 400 when the
  value is empty, over 256 bytes, not UTF-8 or carries a control character.
  Behind a reverse proxy that authenticates people, with no token list,
  `delegating_tokens` now works on its own: the proxy injects the delegating
  bearer and the header only for the relay's account and strips the header for
  everyone else. Such a call may write even with `allow_unauthenticated_writes`
  off, attributed to the named person; the bearer without the header stays an
  anonymous call, and nothing else is granted (reads and OTLP ingest still need
  no credential).
- **Every event names its producer, and an as-of read says who asserted a
  thing then** (ADR 0037). Entity and relation events carry the
  `service.instance.id` of the observation that wrote them (new optional
  protobuf field; empty on a cascade, a relation expiry, and events written
  before). `asserted_by` and `collected_by` on an as-of read now name the
  producers whose latest event about the thing falls within the 15 minutes
  before the instant, instead of being withheld; the provenance sentence
  states that rule and counts events with no producer. Measured cost: about
  30 bytes per event in the store. Snapshots are unchanged; an older build
  ignores the field.
- **A host identity claimed twice is reported, in both directions, and a
  replaced machine too.** Toise holds the claims and merges or splits
  nothing: which machine holds the identity is settled at the source.
  - From the event log, the same on every replica and across restarts:
    a host name shared by several live hosts (`shared_host_name`; short
    and full spellings meet, an IP address or `localhost` is no name), and
    a host that replaced others under its name within 30 days of event
    time (`replaced_host_id`: hardware replaced, a migration, a reinstall).
    The projection keeps a host history fed by the log and carried in the
    snapshot's liveness section, which a build without it ignores.
  - From the node receiving the exports only, because the log does not
    record which agent sent an event: one `host.id` reported by several
    agents (`shared_host_id`, machines cloned with one firmware UUID or
    `MachineGuid`). A node that received nothing for a tenant publishes
    no such series rather than a zero.
  - Surfaces: the gauge `toise_identity_conflicts{tenant, reason}`, also
    covering `shared_instance_id`; the counter
    `toise_ingest_identity_conflicts_total` for `shared_host_id`; and a
    `host_claim` block on the host in `get_entity`, naming the agents, the
    hosts sharing the name, or the identities this host replaced.

### Fixed

- **GraphQL error responses no longer panic in tracing.** A request that
  failed before an operation existed (for example a validation error) made
  the tracing interceptor ask for a missing operation context and panic;
  gqlgen recovered it, but the client got an internal error instead of the
  real one.

- **`change_digest` is pinned in the MCP tool contract.** It was registered
  but missing from `testdata/tool_contract.golden`, so its shape could change
  unnoticed. A test now fails when a registered tool is not pinned.

## [0.32.2] - 2026-12-16

### Fixed

- **Ingest no longer slows down with the size of the graph.** Since 0.32.1,
  every ingested record whose producer had no remembered relation list (a
  record without embedded relationships, or the first one after a restart)
  looked up its stale relations by scanning every relation in the graph. On
  a network fleet of tens of thousands of entities, an export of a few
  thousand interface records took longer than the 5 s default deadline of
  an OTLP collector, which then sent the same batch again without end. The
  lookup now uses the adjacency index and costs the entity's own degree: on
  a synthetic graph of 12,000 entities, an export of 4,000 interface records
  drops from 1.1 s and 6.2 GB allocated to about 50 ms and 34 MB, the level
  of 0.32.0. Cascade deletions used the same full scan and are faster too.
  A test now fails if this lookup grows with the graph again.

## [0.32.1] - 2026-12-14

### Fixed

- An edge carried in an entity's relationships is no longer kept after its
  source stopped listing it when the server restarted in between. The memory
  of what each source last listed lived only in the process, so the first
  emit after a restart added the new edge and never removed the old one, and
  two replicas restarted at different times disagreed until the source moved
  again (a MAC address hopping between ports, up to a day later). An empty
  memory is now completed from the per-producer relation references, which
  survive a restart.

## [0.32.0] - 2026-12-14

### Changed

- **The server sets a memory limit for the Go runtime by default.** On
  Linux it uses 90 % of the container's limit, or of the machine's memory,
  so the garbage collector tightens near the limit instead of letting the
  heap double and the kernel kill the process. `GOMEMLIMIT`, when set,
  always wins (including `off`). The boot log names the limit and its
  source.
- **The projection keeps one copy of the graph instead of two.** The
  persistent maps that serve lock-free snapshots are now the only store of
  live entities, relations and the fingerprint index; the Go maps that
  duplicated them are gone. Heap per entity falls below its level before
  the snapshot work (1,248 bytes against 1,427 at one million entities),
  and counting live entities no longer walks the whole graph.
- **Group summaries walk the graph snapshot in place.** A summary that the
  ingestion counters cannot answer, inheritance included, no longer copies
  every entity and relation into lists first: it ranges the immutable
  snapshot and keeps only one small entry per grouped entity and the
  placement edges. With the key spelling no longer copying the governance
  table per entity, a summary with inheritance over one million entities
  allocates 0.6 GB instead of 2.0 GB and runs about twice as fast.
- **A group summary with inheritance is several times faster.** Entities
  get a dense index in one pass, relations are walked once, and the
  inheritance walk and the counting run over flat arrays instead of maps
  of per-entity slices; the persistent store is no longer queried for each
  relation endpoint. On a snapshot, the entity and relation walks are split
  across the available cores. At one million entities the summary of every
  entity by site falls from 8.8 s to under a second, and allocates 193 MiB
  instead of 571 MiB. The result is unchanged.
- **Long listings read a snapshot and no longer block ingestion at all.** The
  projection keeps an immutable copy of the live entities, the relations and
  the fingerprint index, kept up to date by each applied event and published
  atomically when a reader asks for it. Listing entities or relations, and
  the group summary, read that snapshot without taking the projection's
  lock, and the summary takes entities and relations from the same instant.
  Measured at five million entities: the longest event application during
  a long read falls from 297 ms to 0.17 ms, and ingestion during the read
  equals ingestion alone. The cost: about 20 % more heap per entity, and
  ingestion without a reader drops from about 400,000 to 177,000 events/s,
  still several times what the journal sustains.
- **A long read no longer stalls ingestion for seconds.** Listing entities or
  relations (behind `groupSummary`, the first page of `entities`, and the
  relations listing) sorted the whole result while holding the projection's
  read lock, so every incoming event waited for the sort. The sort now runs
  after the lock is released. At one million entities, the longest event
  application during a group summary falls from 427 ms to 22 ms, and
  ingestion during the read from about 100,000 to 460,000 events/s.
- **`groupSummary` without inheritance answers from counters.** For the
  governance keys (`service.namespace`, `service.criticality`, the owner,
  location and lifecycle keys, under any of their spellings), the projection
  keeps per-value counts of entities and of relations within and between
  groups, maintained at ingestion. A summary with `inherit: false` (MCP
  `no_inherit: true`) then costs what its answer costs: 82 µs and 31 KB at one
  million entities, where listing the graph took 1.3 s and allocated 1.6 GB,
  and ran out of memory at ten million in 24 GB. Results are identical. Other
  keys, and summaries with inheritance, still read the whole graph. Applying
  an event costs about 2 µs instead of 1.2 µs in the projection.
- **Impact no longer slows down with the size of the fleet.** Finding the
  endpoints that resolve onto a failed listener or host used to resolve every
  network endpoint of the tenant, each resolution scanning the whole graph:
  one `impact` call took 0.56 s and allocated 2 GB on a 12 000-entity graph,
  and 75 s on 100 000. The projection now keeps lookup indexes, maintained at
  ingestion, for hosts by `host.id`, listeners by bind address, addresses and
  endpoints, so `impact` and `resolved_entity` in `get_neighbors` cost what
  their answer costs: 58 µs at 12 000 entities, 162 µs at 100 000. Results
  are unchanged, including order; the resolution is still computed at read
  time and never written to the log. The indexes add about 2 % to memory.

### Fixed

- **Deleting an entity the projection does not hold no longer leaves a
  phantom tombstone (#709).** A delete whose create had aged out of
  retention, or of an id never seen, took a slot under the tombstone cap,
  so it could evict a real tombstone and break the resurrection of that
  identity; snapshots also wrote it out as an entity with an empty id. Such
  a delete now changes nothing.
- **An entity whose type changed was still counted and listed under its old
  type.** The per-type index only ever gained ids, so `CountByType`,
  `EntitiesOfType` and identity lookups by type kept the entity under every
  type it had held. It now leaves its previous type's set when its type
  changes.
- **Lookup by identity fingerprint could miss or misdirect (#706).** When an
  entity changed identity through an event other than `identity_changed`,
  its old fingerprint kept pointing to it. And when two live entities shared
  a fingerprint, deleting the indexed one dropped the other from the index.
  The index now removes a fingerprint only for the entity it points to, and
  hands it to another live holder when there is one.

## [0.31.0] - 2026-12-10

### Added

- **Relations name their endpoints by fingerprint.** Every relation the
  GraphQL API returns carries `fromFingerprint` and `toFingerprint`, and the
  MCP relations of `recent_changes`, `entity_history` and `graph_diff` carry
  `from_fingerprint` and `to_fingerprint`: the `identityFingerprint` of each
  end. A client can join relations to entities on them whichever replica
  answers, and across an entity re-minted after a silence. They resolve
  against the graph that answers, the as-of graph included; in a diff, an
  endpoint created and deleted inside the window is still named. They are
  null only when the answering replica does not know the endpoint.
- **`entities` and `relations` leave out types on the server.**
  `EntityFilter.excludeTypes` drops entities of the given types, and
  `RelationFilter.excludeEndpointTypes` drops relations with either end of one
  of them, before paging: every page of `first` is full, and `totalCount` is
  exactly what a client hiding those types will draw.
- **`groupSummary` counts the graph per value of one attribute.** GraphQL
  `groupSummary(key, inherit, includeTypes, excludeTypes, asOf)` and MCP
  `group_summary` group the entities by one attribute key, a site, a team or
  `service.namespace`, every spelling of a renamed key included, and count them
  per group and type, with how many carry the value themselves, then count
  relations within each group and between groups. The counts add up to the totals. An entity without
  the value takes it from what it is placed on (`runs_on`, `scheduled_on`,
  `installed_on`, `bound_to`, `listens_on`, `has_interface`, `has_route`),
  never along a dependency, and the answer is the same on every replica. The
  type filters decide what is counted, not which group an entity belongs to.
  A client can open a graph too large to draw on this summary.

## [0.30.0] - 2026-12-09

### Added

- **`recentChanges` counts its window per change type.** The connection
  carries `byChangeType`, the matching events of each change type over the
  whole window, after every filter and before the page bound, so a reader
  holding one page still sees what the window holds. Counting adds no read of
  the log. `entityHistory` leaves it null.

### Changed

- **The help text of `toise_maintenance_runs_total` says that `canceled`
  only moves during shutdown.** Passes are counted canceled only while the
  process stops, after the last scrape, so the series is not seen in
  operation; the operations guide says the same.

## [0.29.0] - 2026-12-07

### Added

- **`toise-probe --scenario endpoint`.** A client that declares a dependency
  on a network endpoint, and the server whose listener that endpoint resolves
  onto, so the impact of the listener reaches the client through the
  read-time endpoint resolution over the normal producer path. The probe also
  gains `--tenant` (sent as `x-scope-orgid`), `--tls`, and a bearer token read
  from `TOISE_PROBE_TOKEN`, never from a flag, and refused without `--tls`
  except toward a loopback address. A replay test pins what the
  scenario emits and what impact makes of it.

### Fixed

- **A clean shutdown ships the log tail.** Log shipping ran only on its
  ticker, so a planned stop left every event written since the last tick out
  of the backup until the next start. On shutdown the server now ships each
  tenant's tail once more, within ten seconds in all; a tenant it cannot
  reach in time is logged by name. Events still arriving during that last
  ship wait for the next start, as before. A ship interrupted mid-write,
  landed or not, resumes from the sink without a gap or an overlap.
- **`entity_history` no longer sends the caller back to itself.** A handle
  that no longer resolves now names what works: the entity id, taken from
  the deletion in `recent_changes` or `graph_diff`.
- **A pass cut by shutdown no longer reads as a failure.** Maintenance
  passes in flight when the server stops (log shipping, annotation sync,
  compaction, snapshots) returned `context canceled` and were logged at
  ERROR and counted as `outcome="error"`. They are now logged at INFO as
  "interrupted by shutdown" and counted as `outcome="canceled"`, so an
  alert on `outcome="error"` fires only on real failures. The `canceled`
  count only moves during shutdown, after the last scrape, so it is not
  seen in operation; the log line is the signal. Only a
  cancellation of the server's own lifetime counts: a failure that wraps
  `context.Canceled` while the server runs stays an error.
- **The first log ship after a start no longer lists every segment.** A
  process found where to resume by listing the tenant's whole shipping
  prefix, which never shrinks while retention is off; on S3 that is one
  round trip per thousand segments, and the first ship of each tenant
  came minutes after start. The cursor now comes from the head marker,
  plus a listing of only the keys after it, which still picks up a
  segment that landed without its marker. A sink without start-after
  listing, or a prefix without a marker, uses the full listing as before.
- **The `graphDiff` description said its filters restrict everything.**
  `entityType` filters entity changes only and `relationType` relation
  changes only; the schema now says so.

## [0.28.0] - 2026-12-04

### Added

- **`impact` on the GraphQL API.** What a failure of an entity would reach,
  as the MCP `impact_of` tool answers it: the same traversal, including the
  dependencies declared toward a network endpoint that resolves onto the
  failed listener or host (`via: "resolved_endpoint"`), counts per type, and
  the same_as aliases folded into the origin.
- **`graphDiff` on the GraphQL API.** The net difference between two instants,
  as the MCP `graph_diff` tool serves it: created, deleted (with who authored
  each disappearance), changed and transient entities and relations, totals
  that always count everything, an optional entity or relation type, and the
  retention caveat when the window reaches past the horizon.
- **`producers` on the GraphQL API.** One row per producer and collection
  scope still holding something in the tenant, with when Toise last heard it
  and its age in seconds.
- **`recentChanges(entityType:)`** keeps only changes to one type of entity,
  filtered before the page bound.

## [0.27.0] - 2026-12-01

### Changed

- **The OpenTelemetry convention types are checked, not only listed.** An
  entity of one of these types whose identity keys are not the convention's is
  refused, with the expected keys in the reason; `part_of` and `scheduled_on`
  refuse an edge between the wrong types. A type the conventions define without
  an identity is refused with that reason rather than as unknown. Labels and
  `describe_type` use the public names, and `key_aliases` gains a `kind` field
  and the `pod` to `k8s.pod` row.
- **A refused or failed restore writes nothing it did not create.** A target
  that already holds a store is refused before anything is opened, and a
  failure in a pre-existing empty directory removes only what the restore
  wrote. The missing range is printed in the hexadecimal of the segment names;
  compaction logs base deletions, and the server logs its retention settings at
  start.
- **Keys that carried no namespace get one, and `pod` answers as `k8s.pod`.**
  On `network.interface`: `oper_state`, `admin_state`, `mtu`, `speed` and `mac`
  become `network.interface.operational_state`, `.admin_state`, `.mtu`,
  `.bandwidth` and `.physical_address`, the names proposed in OpenTelemetry,
  and `duplex` becomes `toise.duplex`. `mac` on a `network.neighbor`, `vmid`,
  `sys.name`, `confidence` and `basis` become `toise.mac`, `toise.vmid`,
  `toise.sys.name`, `toise.relationship.confidence` and
  `toise.relationship.basis`. The entity type `pod` answers as `k8s.pod`, its
  OpenTelemetry name. Producers may send either spelling; answers use the new
  one; filters and handles accept both. Stored history, identities and
  fingerprints are unchanged, so nothing is re-minted and annotations stay
  attached. A consumer that compares a type to `pod` or reads one of these keys
  by its old name must accept the new one. The table is in the user guide
  (Key names) and in `describe_schema` as `key_aliases`.
- **`restore-log` fetches 32 segments ahead, set with `--fetches`.** It read one segment
  at a time, so a restore straight from S3 ran at the speed of one request:
  about 220 KiB/s, some 55 hours for a 44 GiB log, which made a direct
  restore unusable in an incident. Segments are now downloaded and decoded
  concurrently, 32 in flight by default and up to 256 with `--fetches`, and
  applied strictly in sequence order; memory stays bounded by that window.
  Segments are small, so the restore is bound by request latency: eight in
  flight held a real restore from a remote bucket near 1.2 MB/s, where 32
  parallel requests reached 47 MiB/s. The whole chain is checked from
  the segment names before anything is applied, so a missing segment now
  fails the restore before the first event rather than halfway through. A
  fetch, decode or write error stops the remaining downloads and names the
  segment.

### Added

- **OpenTelemetry entity types are accepted as they are.** The registry holds
  the semantic-conventions v1.45.0 entity types that define an identity
  (`k8s.deployment`, `k8s.namespace`, `service`, `cicd.pipeline`, and the
  rest), each with its display name, and the `part_of` and `scheduled_on`
  relations of the entity-events specification. A producer following the
  conventions no longer needs `accept_unknown_types` for them. Requires
  `pkg/emit` v0.18.0.
- **`pkg/emit` names the 0.27 vocabulary.** `wire` lists the OpenTelemetry
  semantic-conventions v1.45.0 entity types that carry an identity
  (`SemconvEntityTypes`), the `part_of` and `scheduled_on` relations, and the
  new key spellings: `network.interface.operational_state`, `.admin_state`,
  `.mtu`, `.bandwidth` and `.physical_address`, `toise.duplex`, `toise.mac`,
  `toise.vmid`, `toise.sys.name`, `toise.relationship.confidence` and
  `toise.relationship.basis`, plus `k8s.pod` as the convention name of `pod`.
  The conformance kit applies the same checks to either spelling of a key. The
  SDK itself keeps emitting the historic spellings, so producers built on it
  work with every server version.
- **A restore detects a lost end of chain.** The shipper writes a head marker
  (`<tenant>/head`) with the last sequence it shipped, and `restore-log` fails,
  naming the missing range, when the segments stop before it. Each tenant's
  restore states the history it holds, a failed restore removes the tenant
  directory it created, and compaction logs every base it writes and every
  deletion it makes.
- **`toise_logship_segments_total`, `toise_logship_events_total` and
  `toise_logship_last_shipped_timestamp_seconds`, per tenant, say whether
  shipped segments actually leave.** Failed passes were already counted, but
  a pass that succeeded while shipping nothing looked like a healthy one, and
  the only trace of a real shipment was a log line. The timestamp moves only
  when a segment is written, so an alert on its age catches a silent shipper.
- **`log_shipping_s3_annotations_prefix` lets replicas that ship under one
  prefix each still share operator annotations.** Annotations were synced
  under the segment prefix, so the only way for two replicas to share them
  was to share a segment prefix, which mixes two chains a restore refuses.
  Empty keeps today's layout.
- **`toise_entities_display_name_contested{tenant}`, and a `contested_name`
  block on `get_entity`, name an identity two real resources resolve to.**
  The engine has long counted entities whose display name takes a value
  again after a different one (each producer rewriting the entity in turn),
  but nothing read the count. The gauge gives it per tenant; the MCP block
  lists the alternating names on the entity itself. Both are live state; the
  block is never rebuilt for an `as_of` read.
- **`toise_host_software_artifact_type_outside_list{tenant, artifact_type}`
  shows installed packages whose `artifact.type` is outside the frozen set.**
  The engine stores such a value as sent, so a producer error stayed in the
  graph with no trace. Reserved values (`snap`, `flatpak`, `winget`) are
  counted each on its own and everything else as `other`; no raw value
  becomes a label. `toise_host_software_entities{tenant}` gives the
  population. Counted from the graph without copying entities.

## [0.26.1] - 2026-12-01

### Added

- **`host.software` and `installed_on` are registered in the engine.** One
  installed package per host, keyed `{host.id, artifact.type,
  senhub.software.id}`, displayed by `artifact.name`, linked to its host by
  `installed_on` (structural; a host failing reaches what is installed on it,
  never the reverse). The identity row, the frozen `artifact.type` values and
  the collection rules are in the agent contract. Requires `pkg/emit`
  v0.17.0. A producer may enable software collection once a Toise carrying
  this change runs; before that, every such record is refused.
- **`toise_producer_last_seen_timestamp_seconds{tenant, producer, scope}`
  says when each producer last spoke (#474).** Freshness existed on the read
  surfaces but no series carried it, so a "silent producer" panel or alert
  could only use late symptoms such as `toise_entities` falling. The gauge is
  one series per producer and collection method, read from the liveness state
  the engine already keeps, with no scan of the log. It is filtered by tenant
  like the other per-tenant series, leaves when the speaker's last reference
  is swept, and is reseeded after a restart for references that declared an
  interval. A replica that only receives the shipped log has no liveness and
  exports nothing for it.
- **Tenants can be added without a restart (#638).** On `SIGHUP` the server
  re-reads its configuration file, validates it with the boot rules and applies
  `tenant_allowlist`, `max_tenants`, `tenant_names`,
  `tenant_retention_max_age`, `tenant_tokens`, `tenant_read_tokens` and
  `tenant_ingest_tokens` in one atomic swap; an invalid file changes nothing.
  Every other key still needs a restart and is reported as ignored. New
  metrics: `toise_config_reloads_total{outcome}` and
  `toise_config_last_reload_success_timestamp_seconds`.
- **`host.software` and `installed_on` in the emit SDK vocabulary**
  (`pkg/emit/wire`, next SDK tag). One installed package per host, keyed
  `{host.id, artifact.type, senhub.software.id}`, linked to its host by
  `installed_on`. The engine registers both in a separate change once this SDK
  version is published. **A producer must not enable software collection until
  a Toise that registers the type is running**: until then every such record
  is refused.
- **`toise_events_appended_total{change_type}` shows what the log is made
  of.** `toise_events_total` is one number, so nobody could tell a log that
  grows by heartbeats, which coalescing keeps cheap, from one that grows by
  flapping, which costs several records per flap. The new counter counts the
  events appended since process start by change type, summed across tenants,
  at zero for a type not yet seen. It is incremented in memory on append and
  resets at restart; nothing scans the log. `toise_events_total` is unchanged.
- **Bound the log-shipping target with periodic base segments (#635).**
  Shipped segments were kept forever, because a restore needs an unbroken
  chain from sequence 0. The new `log_shipping_retention` key (default `0`:
  unchanged behavior, nothing is written or deleted; `168h` recommended) and
  `log_shipping_base_interval` (default `24h`) write a periodic
  `<tenant>/base-<sequence>.seg.zst` holding the local log up to the last
  shipped sequence, verify it by reading it back, and only then delete the
  segments and older bases made redundant by the newest base that is at least
  `log_shipping_retention` old. Restore starts from the newest base and still
  rejects any gap or overlap after it. Never put a lifecycle rule on the
  bucket.

### Fixed

- **A restore falls back to the previous base segment when the newest one
  is unreadable.** Restore used to start from the newest base only, so one
  damaged object made the whole shipped backup unusable although an older
  base and every segment after it were still in the target. It now tries the
  bases from newest to oldest, chooses before applying anything, warns about
  every base it skipped, and refuses rather than restoring an empty log.
- **A log restored from a base segment now refuses as-of reads older than the
  history it holds (#635).** Restore re-appended the events but left the
  store's prune horizon unset, so an as-of read before the base's history
  was answered from partial data instead of being refused. Restore now sets
  the horizon recorded in the base, and a store that holds no events no
  longer forgets a persisted horizon or snapshot reference when reopened.
- **Shipped log segments are now zstd-compressed.** Segments sent to the
  log-shipping target were raw framed protobuf, and the target keeps them
  until something removes them, so it grew by gigabytes a day. New segments
  are written as `<from>-<to>.seg.zst`; restore reads both formats as one
  validated chain, so an existing shipped log continues without a gap. No
  configuration change.
- **A restart no longer forgets recent deletions.** Soft-deleted entities were
  left out of the projection snapshot, so a deletion older than the last
  snapshot lost its tombstone at restart, and a producer returning within the
  resurrection grace window got a new id: the entity's history split. The
  snapshot now carries every tombstone, in deletion order, with its grace
  window anchored on the original deletion.
- **A failed liveness sweep no longer leaves entities live and untracked
  (#553).** The sweep stages every expiry into one batch and dropped each
  producer reference as it went; when the batch failed to persist, nothing
  expired but the references were already gone, so no later sweep could see
  those entities or edges again, and a snapshot taken afterwards made the loss
  permanent. Every reference change the sweep makes is now undone when its
  flush fails, so the next sweep retries the same expiries.
- **An annotation now records who wrote it (#628).** Both write surfaces
  stored an empty author and the audit record carried no actor, so a
  contested note could not be traced. The authenticated principal is now
  stored as the annotation author and as the audit `actor`: `token:` plus
  a short prefix of the token's SHA-256 for a static token, `oidc:` plus
  the `sub` claim for an OIDC bearer, `unauthenticated` when auth is off,
  and `local` on MCP over stdio. The author is never taken from the
  request.
- **Two machines sharing one `service.instance.id` no longer retract each
  other's embedded edges.** The reconciler now also keys on the Resource's
  `host.id`, so each machine diffs only against its own assertions and both
  edges coexist; the removal is no longer attributed to the producer for
  another machine's edge. Without `host.id` the behavior is unchanged. The
  conflict is named: `toise_ingest_producer_conflicts_total` (tenant, reason),
  one warning per producer per window, and a `producer_conflict` block on
  `get_entity` for the producer's `service.instance`, listing the `host.id`
  values (#630).

- **`find_path` no longer reports two hosts behind one gateway as connected.**
  Routes naming the same next-hop address came back `reachable: true` with no
  convergence, although both only emit towards the gateway. The shared address
  is now returned as a convergence, with a note saying it is not evidence of a
  path between the two ends (#555).

## [0.26.0] - 2026-11-16

The resurrection bound becomes configurable, a tenant allowlist now also
governs ingest into `default`, and one refused producer no longer fails a
whole OTLP export. No wire-contract break, no data migration: a 0.22 or
later data directory upgrades in place. To roll back to 0.25.1, remove
`tombstone_cap` from the configuration first: 0.25.1 refuses unknown keys.
**Behavior change:** with a non-empty `tenant_allowlist` that does not list
`default`, unlabeled data is now refused instead of filed under `default`.

### Added

- **`tombstone_cap` makes the resurrection bound configurable.** Per tenant,
  the projection keeps at most this many deleted entities resurrectable
  (default 1024, unchanged). Before, the bound was fixed, so raising
  `resurrection_grace` did not help a tenant with more deletions than that
  inside the window: the oldest still came back under a fresh id. Set with
  `tombstone_cap`, `TOISE_TOMBSTONE_CAP` or `--tombstone-cap`; applied when a
  tenant is opened, so a change needs a restart.

### Changed

- **A tenant allowlist now also governs ingest into `default`.** With a
  non-empty `tenant_allowlist` that does not list `default`, an export with
  no `X-Scope-OrgID` and no `tenant.id` is refused (InvalidArgument) instead
  of being filed under `default`. Before, `default` accepted writes whatever
  the allowlist said, so unlabeled data landed in a tenant the operator had
  not allowed. No allowlist: unchanged. The `default` tenant still opens and
  stays readable. If you set an allowlist and rely on `default`, add it to
  the list. The startup log line `default tenant ingest policy` says which
  applies.

### Fixed

- **One refused producer no longer costs the others their data.** When an
  OTLP export carried several ResourceLogs and one was refused for a tenant
  reason (tenant not allowed, invalid `tenant.id`, token not bound to the
  tenant), the whole export failed: the ResourceLogs before it were kept,
  the ones after it were never read, and the collector dropped the request
  as permanent. The refused ResourceLogs is now reported through OTLP
  partial success (`rejected_log_records`, with the reason) and the others
  are ingested. An export whose every ResourceLogs is refused still fails
  with the same status as before.

## [0.25.1] - 2026-11-13

`change_digest` examples now name the host they sit on. No wire-contract
break, no data migration: a 0.22 or later data directory upgrades in place,
and a 0.25.0 server can be rolled back to from this release.

### Added

- **`change_digest` examples name the host they sit on.** Each example now
  carries `host` (`host.name`, else `host.id`) and `host_fingerprint`, so a
  reader sees "shop on a1" and can open that host without one more call per
  example. The host is found through the entity's `host.id` identity key, else
  the nearest host within two hops, counting the links removed during the
  window so an entity that disappeared still names its host. Both fields are
  absent when the example is itself a host, when no host is found, and when
  two hosts are equally near: the answer never guesses. Additive: no field
  changes meaning.

## [0.25.0] - 2026-11-13

Each server now names its exact build (`/version`), a release binary can be
rebuilt byte for byte from its tag, Toise emits OpenTelemetry traces when an
OTLP endpoint is set, and the new MCP tool `change_digest` reads what changed
just before an alert. No wire-contract break, no data migration: a 0.22 or
later data directory upgrades in place. One metric change can affect a
dashboard: the producer-defect counters gain a `tenant` label (see Changed).

### Added

- **`change_digest`: what changed just before an instant, in groups a person
  can read.** A new MCP tool reads the 15 minutes to 1 hour before an instant,
  typically an alert's start, and folds the changes into groups: kind of
  change, kind of thing, changed keys, collector and disappearance source,
  each with an exact count, its first and last instant, up to five examples
  newest first, and a stable id. Every group carries a label twice: as
  `label_key` plus `label_params`, for a consumer to render in its reader's
  language with the same numbers, and as an English sentence. An optional
  scope narrows it to one entity and its neighbors up to two hops, including a
  neighbor that was linked or unlinked during the window, so a machine that
  vanished just before the alert is still caught. Heartbeats are excluded.
  Groups are ordered newest first and are not ranked: Toise states what
  changed, and the consumer decides what matters. Longer spans stay with
  `graph_diff`; this tool refuses a window over an hour.
- **Toise emits OpenTelemetry traces.** Until now it emitted none, so a slow
  read or a stalled ingest could only be explained from logs and counters.
  Set `OTEL_EXPORTER_OTLP_ENDPOINT` and Toise exports, over OTLP/gRPC or
  OTLP/HTTP (`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`), one span
  per HTTP request (named by route), per OTLP ingest export, per GraphQL
  operation and per MCP method or tool call, with `service.version` set to the
  build. Without that variable nothing changes: no connection, no cost, which
  keeps zero-config intact, and a tracing misconfiguration is logged rather
  than stopping the server. The standard `OTEL_*` variables apply. GraphQL and
  MCP spans carry `toise.tenant`, and HTTP spans the request query, which can
  name a tenant: send them only to a backend trusted with tenant names.

- **`/version`, and a `version` line that names the build in full.** Each
  server now says which build it runs: `GET /version` returns
  `{"version","commit","built"}` and `toise-server version` prints the same
  three fields on one line, with the full commit and the UTC time of that
  commit.
  Until now the version could only be read on `/metrics`, short commit and no
  date, so it could not be told apart between two builds of one tag.
  `/version` is authenticated like `/metrics` and public only under
  `metrics_public`: an exact build tells an anonymous caller which
  vulnerability to aim at. A container image can no longer be built without
  its version, commit and build time, so no image reports a placeholder.
- **A release binary can be rebuilt byte for byte from its tag.** Builds use
  `-trimpath`, no VCS stamp and an empty build id, and the build time is the
  commit time rather than the clock, so the same commit gives the same
  sha256 wherever it is built. `make build-release` reproduces the flags of
  the release archives and the container image, which now pins its Go
  toolchain to the one in `go.mod`.

### Changed

- **The producer-defect counters say which tenant they are about.**
  `toise_discarded_relations_total`, `toise_refused_liveness_promises_total`,
  `toise_refused_liveness_promise_seconds` and
  `toise_identity_alias_conflicts_total` gain a `tenant` label. A discarded
  edge, a refused cadence and a refused alias leave no trace in the graph, so
  these series are the only way anyone learns of them, and a figure that cannot
  be attributed to a client sends the operator to the logs. The bench recorded
  the first two as a reserve on 0.22; the alias-conflict counter, added since,
  had the same gap.

  **Breaking for a dashboard that sums these without `by`:** the new label
  splits the series, one line per tenant where there was one. Use
  `sum without (tenant) (...)` to keep the old shape. A report from a stack
  with no tenant id is kept under `tenant="unknown"`, never dropped.

  The attribution comes from the registry, the only layer that holds the
  mapping: an engine serves one tenant and does not know which, so each stack
  is installed with a reporter bound to its own id. The `_count` companions
  stay unlabeled on purpose: they exist at zero from the first scrape, so an
  alert on an increase needs no series to appear first, which a per-tenant
  series cannot offer.

## [0.24.3] - 2026-11-12

### Fixed

**A pagination cursor from another replica is refused instead of misread
(#605).** Each replica keeps its own journal and mints its own event and
entity identifiers, so the cursors of `recentChanges`, `entityHistory` and
`relations` only mean something on the replica that issued them. A client
whose second request reached the other replica got, for the change feeds, an
empty last page — a truncated list read as complete — and for `relations` a
page starting at an arbitrary point, with holes or duplicates. Nothing said
so.

Each journal now carries a random identifier, minted once and persisted, and
these three reads stamp it into their cursors. A cursor from another journal
is refused with an error that names the remedy: restart the enumeration
without `after` and keep one enumeration on one endpoint. A cursor from the
same journal behaves exactly as before, including when its element vanished
between two pages. Cursors issued before this change carry no stamp and are
still accepted, as before, for the transition. Entity cursors are unchanged:
they are identity fingerprints, the same on every replica.

This makes the failure visible; it does not yet make these cursors portable
between replicas, which needs relation events to carry their endpoints'
fingerprints.

## [0.24.2] - 2026-11-12

### Security

**No reachable vulnerability left in the server binary.** `govulncheck
-mode=binary` on v0.24.1 reported five, all already present in v0.24.0. The
toolchain moves to go1.26.11 (an HTTP/1 server could crash on a
`MaxBytesReader` race, GO-2026-6859), `golang.org/x/net` to 0.62.0
(GO-2026-6866, GO-2026-6860) and `klauspost/compress` to 1.20.2, a panic
(GO-2026-6865). GO-2026-5932, in the unmaintained `x/crypto/openpgp`, has no
upstream fix; Toise never calls it and it is no longer reachable in either
scan. The `go` directive is unchanged and no code changes.

## [0.24.1] - 2026-11-12

### Fixed

**`recentChanges` reads the page, not the whole window.** On a tenant with
392,871 changes in 24 hours, the GraphQL query over 6 or 24 hours timed out
at 10 s and answered 503 — with `first: 1` as with `first: 200` — because the
resolver read and decoded every event of the window before paging it. It now
counts the total from the time index and reads only the page, as the MCP
`recent_changes` tool has done since #351. Measured on a bench tenant twice
that size: 7.0–7.6 s before, 0.67–0.92 s after for `first: 100`, 0.12 s for
`first: 1`, with `totalCount` equal to the MCP total.

Everything a caller observes is unchanged: edges, cursors, `totalCount`,
`hasNextPage`, `endCursor`, `holdsNewest` and `holdsOldest`. Two consequences
of not reading what is not returned, the same ones the MCP tool has: an I/O
error on a record beyond the page no longer fails the query, and an index key
that outlives its record during a concurrent maintenance batch is counted in
`totalCount` for that instant.

## [0.24.0] - 2026-11-09

### Added

**The portal gains a Cartography page served by a relay (#594).** The page
lives in `web/cartography/`, derived from the `examples/graph-viz` example
but kept separate. It only queries named persisted queries with typed
variables: no arbitrary document, no configurable endpoint, no tenant
passed by the page, and the rendering library is served same-origin. It
offers no `asOf` and no subscriptions: the page does not travel through
time, it keeps a heat map of changes. Elements cited by a response are
highlighted by `identity_fingerprint`, never by the local identifier, which
differs between replicas and is regenerated after a silence (ADR 0035).
A questions panel with a table and two browser-side exports protects
textual values against spreadsheet formula injection, and the detail panel
refuses to display contact attributes.

### Changed

**Reading a page no longer materializes or sorts the whole fleet (#598).**
Entity and relation pagination used to copy and sort the entire type once
per page: enumerating a fleet of 16,858 entities sorted that fleet 85
times. Measured at one million entities, a page of 200 drops from 160 MB
allocated to 33.3 KB, and allocation no longer depends on fleet size at
all: 33,344 bytes and 14 allocations per page, identical at one hundred
thousand and at one million. Time remains proportional to the fleet —
30 ms at one hundred thousand, 318 ms at one million — and is not fixed
here. GraphQL entity pagination now orders by identity fingerprint
instead of local identifier, and a relation query filtered by endpoint
goes through the adjacency index instead of scanning every relation, while
`graphScope` reads its counters without copying the tenant twice. The
bounded selection is written as a typed version rather than with the
standard heap library, whose interface boxes one allocation per proposed
element — a pattern a performance gate measured as trading one large
allocation for many small ones. On the path of a small page,
`find_entities` stays at 1,019 allocations per call, unchanged from the
1,020 before this batch.

### Fixed

**A cursor pointing at a vanished entity no longer returns an empty page
claiming to be the last one (#598).** The old cursor was resolved by exact
equality on the local identifier, so when the entity designated by the
cursor disappeared between two pages, the response was an empty page
declaring itself final. A consumer enumerating a live graph over several
seconds saw the list stop early and read it as complete. Ordering by
identity fingerprint closes this hole.

**A `first: 0` request no longer claims to have a next page.** A page of
zero elements has no cursor, so announcing a continuation would loop a
consumer forever; the real size of the set is carried by `totalCount` in
the same response.

### Upgrade notes

**An entity cursor emitted before the key switch is rejected.** An `after`
cursor obtained from an earlier version still decodes without error, and
since a local identifier starts with a digit where a fingerprint starts
with its type name, every entity sorts after it: the response would
silently restart from the first page, and a loader paging in a loop
would re-read the fleet indefinitely without anything telling it. The
cursor shape is now verified, and an unknown cursor is refused while
naming the remedy — restart the enumeration without `after`. Relation
cursors are unchanged and keep working.

## [0.23.0] - 2026-11-05

### Added

- **`cloud.resource` is a registered entity type**, keyed `{azure.resource.id}` —
  the ARM id in lower case. Until now it was registered nowhere, and an
  unregistered type has its record rejected per record with the relationships
  embedded in it dropped alongside, so nothing of the Azure resource model could
  be emitted at all.

  The identity key is ours on purpose. `cloud.resource_id` keeps the casing the
  API returned, because a consumer joins on it to reach Azure's own telemetry and
  we hold **no** upstream rule fixing that rendering — a value we received, on a
  key we do not own, is not ours to normalise. An identity has the opposite
  requirement: identity is byte-exact and Azure returns the same id cased
  differently depending on which API answered.

  The type is **generic** rather than one per service family: the observer polls
  a resource graph, which hands it the provider's identity for the object and
  nothing it could key the service *inside* that object by.

- **`toise_start_time_seconds`**, unlabeled, so a rule can ask how long **this**
  server has been up without joining to `process_start_time_seconds`.

  It exists because three alert rules needed that answer and there was no Toise
  metric for it. Reading `process_start_time_seconds` — which every process in a
  tenant publishes — gave 6391 s of apparent uptime against 239 s of real uptime
  on one park, and had 22 candidate series on another: the guard was silently
  always true. The workaround joined on `(job, instance, target)`, which is a
  cross-join wherever the collection carries none of those labels. **A guard about
  Toise belongs to Toise.**

- **The belief that changes no answer is counted and named.**
  `toise_inert_beliefs_total{tenant, relation_type, reason}` counts belief
  attributes accepted at ingest that no decision will use, and `get_entity`'s
  `canonical` block carries them as `inert`.

  A `same_as` whose `confidence` is absent, non-numeric or outside `[0,1]` is
  stored and the overlay ignores it: the producer believes it published an
  identity join, the consumer reads two separate entities, and nothing said so.
  The block used to answer `nil` both when there was no alias and when the only
  evidence was unreadable — the same answer for two different facts. A belief
  merely **below** the threshold is not reported: the producer said weak on
  purpose, and the threshold is the server's to set.

  `resolves_to` is covered because ingest accepts belief attributes on it exactly
  as on `same_as` while every reader gates on `same_as` alone, so a confidence
  there is parsed, stored and consulted by nothing. Acceptance is not withdrawn —
  that would narrow the wire contract and lose the `basis`, which is the useful
  half (#544).

### Security

- **A write needed no decision, so an instance with no token configured accepted
  one from anybody.** `auth.CanWrite` returned true when nothing had recorded a
  decision, and the HTTP middleware recorded none at all when authentication was
  off: it handed the request straight through. The one write the read surface
  exposes — `annotate_entity`, on MCP and on GraphQL — was therefore open to
  anyone who could reach the port. Reads being open there is the documented
  trusted-network posture; writes being open **with no way to refuse them** was
  not a posture, it was the absence of one.

  `CanWrite` now fails closed, and the decision is recorded on every path. What
  it records comes from **`allow_unauthenticated_writes`**, on by default so a
  trusted-network instance keeps the one write its operator has rather than
  losing it in silence at an upgrade, and **forced off by `production`**, which
  cannot be overridden while that profile is set.

  A transport with no middleware takes the same decision from the same place:
  the stdio MCP server asks the authenticator, so it writes only while nothing
  authenticates. OIDC counts from the moment it is **declared**, not from the
  moment its network discovery produces a verifier — the two differ for the
  whole window in between, and a transport wired inside that window was told
  nothing authenticated (found in qualification, not review).

  An anonymous writer reachable on a non-loopback listener now raises a
  `toise_insecure_config{surface="write",reason="unauthenticated_writes"}`
  condition, and the setting is published as a declaration either way, so
  "locked" reads differently from "not scraped" (#589, #590).

- **The production lockdown says what it overrode.** It winning over the
  individual toggles is deliberate; winning without a word is not. A deployment
  carried `debug_ui: true` under `production` for weeks and its operator
  believed the interface was served, because nothing ever said the profile had
  taken the value away. Startup now names the toggles it turned off that were on
  beneath it.

### Changed

- **`/metrics` is authenticated, and answers only what the caller's token may
  see.** It was public, and its series are labeled by tenant: one
  unauthenticated request named every client on the instance and its ingest
  volume. A global token still gets the whole exposition — the per-tenant labels
  are the only per-client volume signal an operator has, and removing them would
  cost more than the exposure did. A tenant-scoped token gets its own series and
  nothing else, the server-wide families included, because their presence alone
  tells a scoped reader that other tenants exist.

  The rule is not new. The debug UI already withholds the tenant list from a
  scoped reader, for this exact reason (ADR 0028); this route was simply never
  held to it. What made it worse than the audit note said is that the route
  **ignored `?tenant=`**: measured on an instance, one authenticated call
  returned all three tenants' series. "Labeled by tenant" and "not partitioned"
  are different findings, and only the second one is true.

  Every scoped answer carries `toise_metrics_scope_info{tenant="..."} 1`. A
  tenant with no series yet and a broken exporter are otherwise the same empty
  body, which is the confusion this product exists to remove — in the
  instrument, again.

  **Breaking for an existing scrape**: a Prometheus job with no bearer gets 401
  on restart. `metrics_public` restores the old behavior for the length of an
  upgrade; the server logs at startup which mode it is in, so nobody has to read
  the config to learn whether this is open.

### Upgrade notes

- **Under `production`, `annotate_entity` is refused.** The profile forces
  `allow_unauthenticated_writes` off, so on an instance with no token configured
  no caller can write at all. This is the point of the change, and it is a
  behavior change for anyone who annotated through an unauthenticated read path:
  **place any annotation you still need before upgrading.** Restoring the
  ability afterwards means configuring a write-capable token — and configuring
  any token enables authentication for *every* reader, so a scrape or a client
  with no bearer gets 401 at the next restart. Decoupling authentication per
  surface is not in this release.

  Nothing changes for an instance that is not under `production`: the setting is
  on by default precisely so a trusted-network deployment does not lose the one
  write its operator has without being told.

- **`rejected` changed grain, so the number does not carry across an upgrade.**
  Before 0.18 the rejected-records counter existed only as a **global** total
  (18369 on the bench instance, for example); it is now
  `toise_ingest_records_total{tenant, result="rejected"}`. Two consequences for
  anyone comparing one version to another: the old total and the sum of the new
  series are not the same object, and the per-tenant series are registered only
  at a tenant's **first ingestion**, so after an upgrade they start from zero.

  A baseline taken right after a migration therefore reads as an improvement when
  nothing improved. Take the baseline, write it down, and compare only forward
  from it.

## [0.22.0] - 2026-10-16

> **`v0.22.0-beta.5` carries the whole of 0.22.0 and supersedes `beta.4`. The
> bench refused `beta.4`, and it was right: a counter added earlier in this very
> release could not fire on a single tenant in production.** The reporter that
> feeds it was installed on the registry *after* boot had already opened every
> persisted tenant, and an engine takes that callback at construction — so the
> engines that hold data kept none. The drop was logged; the series stayed at
> zero. Only a tenant minted after boot ever counted, which is why it passed
> every test and every bench run until someone replayed the case on a tenant that
> already existed.
>
> Two things this says, beyond the wiring. The setters' own comment asserted
> "tenants open lazily on first use" — true the day it was written, false since
> boot began opening persisted tenants eagerly; the knob next to them was updated
> for that change and these were not. **A comment that was once true is how a
> defect becomes invisible.** And the shape is this release's own: a measurement
> that reads as good news when it is measuring nothing. Zero discarded edges and
> no discarded edges are indistinguishable from the outside — the same confusion
> between an absence and an answer that every other entry here corrects, this
> time in the instrument rather than in the graph.
>
> The refused-promise counter had the identical defect and nobody had reported
> it. Both are fixed, both reach the stacks already open, and both are now
> installed before the receiver accepts an observation.
>
> **`v0.22.0-beta.4` carries the whole of 0.22.0 and supersedes `beta.3`, for the
> same reason `beta.3` superseded a qualified `beta.2`: preparing the
> qualification found the gap.** This time it surfaced while proving a reader's
> compatibility rather than while reading our own code — the third time running
> that the defect came from someone else's question.
>
> - **an `as_of` read no longer borrows the present.** Who asserts an entity, and
>   how often it is observed, are live state: replaying the log does not rebuild
>   them. The read surface filled those fields from the live table anyway, so a
>   past-instant answer named the producers asserting the entity **today** beside
>   its state **then**. That is a false attribution, not an approximation — and it
>   is the worst shape of the defect this release exists to correct: every other
>   one was an absence that failed to declare itself, and an absence at least
>   leaves a reader looking. A false value stops him.
>
>   **The withholding was designed, documented in four schema texts, and never
>   wired.** Both guards tested for a missing cadence source, a condition that is
>   never true on an `as_of` read because the cadence is wired once per server and
>   not per request. The contract stated the intent; the code answered from the
>   present. A consumer reading the contract to decide whether to trust the field
>   was given the opposite of the truth.
>
>   Two consequences beyond the wrong names. **The fix shipped in `beta.3` could
>   never fire on this path**: it keys on a live reference count, zero for an
>   entity since gone, so the production host that sat anonymously asserted for
>   eight weeks reads as unclaimed when relived at the instant it was true. And a
>   cadence quoted beside a past state **states a bound that was never measured**;
>   the answer already admitted that bound "is not recoverable for past
>   observations".
>
>   A withheld field now carries a sentence naming what it costs the reader and
>   how to get the answer, because two null fields and no explanation cannot tell
>   *withheld* from *unanswerable*. `observation_interval` gains `unknown`,
>   distinct from `none`, which means nobody promised a refresh.
>
> - **the GraphQL schema consumers actually read was stale.** The served copy is
>   the one embedded in generated code, and documentation fixes already merged had
>   reached nobody. Creation was still served as "the entity did not exist before
>   this event" — the inverse of the contract, and precisely the conclusion this
>   product exists to prevent: the graph is exactly as complete as its producers,
>   so absence is never evidence of absence. Descriptions only; no field, no
>   behaviour.
>
> **GraphQL keeps the defect, by decision, and now says so.** A field resolver
> receives only its object and cannot know the query named an instant; threading
> that is a separate change. No consumer selects those fields on an `asOf` query
> today — the one that reads this surface asks for six fields, none of them these
> — so the schema warns rather than misleads, and the real guard is a decision of
> its own.
>
> **What the bench qualified on `beta.3` stays acquired.** The change withholds on
> one read path and adds no decision to the ingestion, liveness or restore paths.
> The tool contract gains one optional field and loses none, so it is additive for
> every consumer. The narrow qualification is therefore: an `as_of` read carries
> neither live provenance nor live cadence and says why, on every tool that takes
> an `as_of`; a live read is unchanged, including the anonymous-producer sentence;
> a calm window still reports nothing; and the reader of this surface parses the
> output without breaking.

> **`v0.22.0-beta.3` carries the whole of 0.22.0 and is the candidate for the
> stable cut.** `beta.2` was qualified on the bench and given a GO; this
> supersedes it rather than shipping it, because `beta.2` left two gaps that were
> found *by the qualification itself* and it would have been dishonest to publish
> a version whose holes we already knew.
>
> - **an empty `asserted_by` now says whether it means unclaimed.** The schema
>   claimed an empty list meant nobody asserts the entity. False, and the false
>   half was the dangerous one: a producer that sent no identity is deliberately
>   not named there — naming it would invent one — so the list reads empty while
>   something actively asserts the entity, refreshed, with nobody to ask and no
>   named producer able to release it. A production host sat in a customer graph
>   in that state for eight weeks, reading as an entity nobody wanted.
> - **the parked edge dropped because the buffer was full is now counted.** The
>   discarded-edge counter covered the two TTL expiries and missed the third drop
>   path, which needs no clock movement at all: at the 4096 cap the oldest parked
>   edge is evicted on the spot. So the counter read **zero under the one
>   condition that loses edges fastest** — a burst, which is also when an operator
>   is least able to pick a WARN line out of a flood. Found because the bench
>   asked what input makes an edge drop and could not make the counter move.
>
> What the bench qualified on `beta.2` stays acquired: the twelve lines of
> production code added since touch no decision on the ingestion, liveness or
> restore paths — one read-only accessor, one reporting call on a path that
> already dropped the edge, and one optional output field. The qualification of
> `beta.3` is therefore narrow: that the provenance sentence appears only in the
> anonymous case and stays silent on healthy entities, that the counter moves on
> both drop paths, and that no consumer breaks on a new optional field.
>
> **What `beta.2` established, and what the stable still has to show.** It
> replaced `beta.1` and closed two half-fixes, both found by thinking about the
> upgrade path rather than by reading a diff:
>
> - **a refused cadence now stays refused across a restart.** The bound guarded
>   live observations only, so a snapshot holding an impossible interval restored
>   it intact — the entity stayed immortal and the read surface quoted the figure
>   back as a legitimate cadence. That is exactly how the production host survived
>   restarts for 56 days. The test then caught a second level: the stored
>   **absolute deadline** has to fall with the promise, or it stays armed in the
>   year 2177.
> - **an embedded edge inherits its speaker's deadline on the source.** It used to
>   carry a zero deadline, which never lapses — sound while entity death was the
>   only way an edge's last asserter could vanish, and broken by the speaker key:
>   a SHARED entity does not die when one speaker withdraws. Measured on the
>   bench, an edge was held by a producer that had explicitly declared its source
>   gone, for as long as the endpoints lived. Not minutes — for ever.
>
> What an upgrade must SHOW, beyond `beta.1`'s three checks: that no legitimate
> cadence is lost after a restore, and that a speaker going quiet takes the edges
> it declared with it while the other speakers keep the shared entity alive.
>
> The criterion that matters most is unchanged and remains the bench's:
> `graph_diff` reporting **nothing** over a window where nothing changed.

**The release where the product stopped holding answers it would not give.** Every
fix here is one shape: Toise knew something and the surface did not carry it. An
impossible cadence recited as a bound. A provenance field that meant two
different things. Forty-seven thousand losses with no trace. A join key that
would have worked for half the cases it was offered for.

None of them was found by reading the code. Each came from someone measuring —
an operator searching logs, a consumer running a fixture, a producer reading its
own emitter — and in four cases the measurement refuted something this
maintainer had asserted.

### Added

- **`host.service`** — a unit the system's supervisor manages: a systemd unit on
  Linux, a Windows service on Windows. One type for both, because it is one
  concept. Identity `{host.id, host.service.name}` with the **full** name the
  supervisor gives: `nginx.service` and `nginx.socket` are two different units,
  and a bare `nginx` fuses them into one entity whose attributes oscillate. Our
  extension of the upstream `host.*` namespace on the `entity.host.cpu`
  precedent — nothing upstream covers this ground, and the two collector-contrib
  receivers on it use divergent local vocabularies. The spelling is **proposed**
  until an upstream experience report settles it; choosing an upstream-owned
  namespace over a private one is deliberate, since a private prefix has no
  collision risk and *guarantees* a re-key the day we converge.
- **`k8s.node`** — the cluster's view of a machine, `{k8s.node.uid}`, carrying
  the role in the cluster rather than facts about the machine. A node cordoned
  while its host is perfectly healthy is what makes the two distinct.
- **A counter for discarded edges**, labelled by relation type and by the type at
  each end. Those three labels are what makes the figure diagnose itself:
  `attached_to / container / network.segment` named a producer's shape and a
  missing emitter at once, where the relation type alone would only have said an
  edge was lost.
- **A counter for refused liveness promises**, by producer and entity type, with
  the largest refused value kept as a gauge. The magnitude is the diagnosis: a
  few times the bound is a misconfiguration, a thousand times over is a unit
  error. An empty producer is reported as `unknown` rather than dropped — the
  instance that motivated this had no producer id either.
- **`host.service.name` and `service.endpoint` as telemetry join keys**, the
  second one **conditionally**: only a listener an active check targets has a
  series carrying it, and offering it to all 483 of them would be a *partial*
  false promise — one that works often enough to be trusted and then returns an
  empty filter. The graph holds the fact that decides, so the key is withheld
  where it cannot work instead of offered everywhere with a caveat to read.

### Fixed

- **A refused cadence stays refused across a restart.** The bound below guarded
  live observations only, and `RestoreLiveness` never went through it, so a
  snapshot holding an impossible interval restored it intact: the entity stayed
  immortal and the resolution block reported the figure as a legitimate cadence
  with nothing marking it as a defect. The stored **absolute deadline** falls with
  the promise too — otherwise refusing the interval alone leaves a deadline armed
  in the year 2177, since a zero interval makes the restore keep what it found.
- **An embedded edge inherits its speaker's deadline on the source.** An embedded
  edge has no interval of its own, so its liveness is derived — and that used to
  mean a zero deadline, which never lapses. Sound while entity death was the only
  way an edge's last asserter could vanish; broken by the speaker key, because a
  **shared** entity does not die when one speaker withdraws, leaving that
  speaker's edge reference with no deadline and no cascade. It now lives exactly
  as long as that speaker's claim on the source: refresh together, lapse
  together, and a delete takes the edge within one interval instead of never. A
  speaker holding no reference on the source inherits nothing and is unchanged.
  Instant release on an explicit delete remains open (#504); this bounds it.
- **An impossible liveness promise is refused, and the refusal says so.** An
  interval is not an observed fact, it is a promise to speak again; ADR 0022
  stands and the entity is kept, only the promise falls. "No cadence" now has
  two causes that must not read alike — nobody promised one, or somebody
  promised an impossible one — and reporting the second as the first is what hid
  a 153-year bound in production for eight weeks.

### Documentation

- **A fact whose two halves have different emitters.** A relation may point at an
  entity its emitter does not produce: the container probe emits `attached_to`,
  the *cluster* probe emits the segment, and they can sit on different hosts
  behind a probe that is off by default. "Emitted with its edge or not at all"
  was written for a producer owning both halves and is not actionable for one
  owning one — it cannot know whether the other emitter runs. So: emit the edge,
  spell the target in the frozen form byte for byte, and the obligation to run
  the other emitter belongs to the **deployment**. That last sentence was the
  missing one. The three relations in this situation are named in a table so
  nobody has to discover it.
- **`rekeyed`**, a delete reason in its own family. A migration had a prescribed
  delete and no prescribed reason, which is why a producer had to ask. Every
  other value claims something happened; here nothing did — the service still
  runs and only its spelling changed. It shares its word with the `basis="rekey"`
  of the bridging edge in the same procedure.
- **How to tell a real commit from a restore artifact.** A restored log
  re-stamps `commit_seq` in batches of a thousand, so after a disaster recovery a
  group holds unrelated changes — exactly when someone is pairing them to find a
  cause. The discriminator is the spread of `recorded_at` inside the group.
  Neither the group's size nor the number of producers in it discriminates, and
  both are stated as **not** discriminating: a mass liveness expiry is one real
  commit holding hundreds of events from several producers, and a guard on either
  would have refused the most interesting signal a graph can carry.

### Known, open, and stated rather than omitted

- An entity nobody asserts **cannot be removed by anyone** (#511): the read
  surface only annotates, the only destructive subcommand drops a whole tenant,
  and a delete from a named producer leaves an anonymous reference untouched. The
  production instance was removed by reproducing the malformation that created
  it, which is a strange thing to require.
- An empty `asserted_by` means two different things (#507), and the worse one —
  something asserts it anonymously — looks like the better one.
- `From` and `To` in the relation registry are read by nothing (#494), so they
  describe rather than constrain; `monitors` declared the wrong target for three
  releases and no test could notice.
- `commit_seq` does not survive a restore (#496), and a replica that receives
  only a shipped log has a complete projection, empty provenance and no liveness,
  with no answer saying so (#493).

## [0.21.0] - 2026-10-14

> **Qualified on the bench and released.** Two prereleases were cut for this,
> because three of the changes below cannot be verified by reading a diff, and
> all three were measured on real data rather than in a test of mine:
>
> - **journal continuity across an upgrade.** A `beta.1` data directory was
>   restarted under `beta.2`: the sequence kept advancing, no parasitic
>   retraction, and provenance unchanged at +2, +5 and +10 minutes.
> - **a deletion's reason reaches the sentence beside it.** A switch was paused
>   for six minutes; fifteen entities disappeared carrying the producer's own
>   word, and the plain-language answer quotes it instead of asserting the
>   opposite, which is what it did before.
> - **the traversal rule**, measured where it decides rather than counted as an
>   opportunity: three queries placed exactly at the tie between two interfaces
>   that heard the same address, and no answer routed through the cache entry.
>   Weak proof — three cases — and the bench says so.
>
> **One reservation stands**: link aggregation is absent from the bench, so the
> half of that rule which concerns an aggregate was never exercised. It is a gap
> in the bench, not a property of the model, and it reopens the day the bench
> gains a bond.
>
> The parked-edge provenance turned out not to be producible through an agent at
> all — the host emits its own next hop, so nothing ever parks — and it is
> covered where that check belongs, by a unit test with two distinct collection
> methods. Removed from the bench's list rather than left as an open question.

**The release where a warning became a control, and a convergence stopped being
read as a route.** Three of the four fixes here were found by someone comparing
two surfaces rather than reading one: a consumer session building a map, the
operating session answering an unrelated question, and a test written the day
before.

Two of them matter past their own fix. `find_path` was joining any two machines
that dial the same object store, resolver or upstream API — a convergence
rendered as a route, and on a fleet that makes a large fraction of host pairs
falsely reachable. And three insecure configuration conditions had been true,
correctly detected and correctly logged, in a production log for months: the
control worked and protected nothing, because a WARN at boot is read once, by
nobody. Insecure configuration is now a metric with an evaluation timestamp, and
the documentation gives the three alert rules a control needs to stop lying.

### Added

- An edge now says who asserts it and how it was collected:
  `via_asserted_by` / `via_collected_by` on `get_neighbors`, and
  `assertedBy` / `collectedBy` on the GraphQL `Relation`. Two edges of one type
  are not the same claim — an adjacency protocol *states* a link, a forwarding
  table or an address cache lets one be *inferred* — and both arrive as
  `connected_to`, so a consumer drawing a map could not show a measurement
  differently from a correlation. The engine held both answers in its
  per-producer reference counts and no read surface returned either (#455).
  The answer is a **set**, including across the collection methods of one
  producer: the liveness reference key became the speaker in the same release
  (see Changed), which is what makes it truthful rather than a rotating value
- `network.neighbor` and `neighbor_of` enter the producer vocabulary in
  `pkg/emit`: a link-layer neighbour an observer saw on one of its own interfaces
  and could not resolve to anything it already holds (ARP/NDP, an FDB line, an
  LLDP remote known by its chassis MAC alone). Identity is the **observer** plus
  the MAC, `{host.id, mac}` — a MAC is not globally unique and a broadcast domain
  carries no assigned identifier, so two observers on one segment hold two
  neighbours for one device, on purpose: a wrong merge is permanent while a split
  is reconciled by a `same_as` belief. It is deliberately not a
  `network.interface`, which would be the phantom port the mapping document
  forbids. Contract, lifecycle (no retraction by absence, ~24 h interval) and
  filters are specified. The engine registers the type, the relation pair
  (`neighbor_of`, neighbour to observing interface, carrying **no impact in
  either direction** like `same_as`: measured, an edge carrying impact from the
  interface made `impact_of` on a host report every ARP neighbour as impacted,
  so a host with a few hundred entries would have claimed a few hundred
  third-party devices) and the display name, on
  `pkg/emit/v0.12.0`. **A producer must not enable emission until a Toise
  carrying the type is deployed**: under the default strict vocabulary the
  records are rejected per record until then, and the conformance kit cannot
  catch that — it validates shape, not registry membership. The observable is
  `toise_ingest_records_total{result="rejected"}`
- `toise-server --version` prints `version (commit)` and exits. Until now the
  version was reachable only from a *running* server — the first line of stdout
  and `toise_build_info{version,commit}` on `/metrics` — so an operator could
  not ask what a file on disk was before deploying it, which is exactly when the
  question is asked, and most sharply when the binary has been renamed

### Changed

- **`resolves_to` and `aggregated_into` are registered, and a crossing rule keeps
  them from inventing paths.** Both enter the engine from `pkg/emit` v0.13.0:
  `resolves_to` ties an unresolved `network.neighbor` to the interface that OWNS
  its MAC — a belief with a basis and a confidence, and deliberately not a
  `same_as`, since a neighbour's identity contains its observer and the canonical
  collapse would drop it; `aggregated_into` ties a physical interface to the
  logical one that aggregates it, without which a path stops at every bond and
  port-channel, which means at every network core and every hypervisor. Neither
  carries impact, and for the aggregate the reason is measured rather than
  cautious: a member failing does not take the aggregate down, that being the
  point of a LAG.

  **The belief-attribute allowlist widens to the second belief edge**, so
  `basis` and `confidence` are no longer dropped at the boundary — it stays a
  list of two rather than a general mechanism, because an edge carrying arbitrary
  attributes is what ADR 0022 refuses.

  **And a per-type crossing rule**: a `network.neighbor`, and a
  `network.interface` entered by `aggregated_into`, may be crossed only by
  entering and leaving through DIFFERENT relation types. Without it the first
  emission of either relation creates a traversable convergence — one MAC heard
  on two interfaces of a host, or traffic appearing to cross from one bond member
  to another — which is #442's error in a new costume. It is per type because the
  general version was refuted within the hour it was proposed: a switch traversed
  enters and leaves by `has_interface`, both times, and that IS forwarding.
  Structurally identical to the two refusals, so only the type separates them.
  The test carries the switch case as its control.
- **A liveness reference now names the SPEAKER — a producer and the collection
  method it spoke through — instead of the producer alone (ADR 0019 amended).**
  Two measured consequences of the old key, and the second is a defect rather
  than a missing answer. `collected_by` reported whichever method spoke last and
  flipped at the cadence of the two, where a consumer needs the set: an agent
  running six collectors got one rotating value. And one method losing sight of
  an edge released the whole producer's reference, **deleting an edge another
  method was still asserting**, which re-created it on its next cycle. Scoping
  the reconciler's diff state per method (below) had fixed the case where two
  methods see *different* things; this is the case where they see the *same*
  thing, and with collectors whose coverage overlaps by construction — host ARP
  and SNMP ARP see the same neighbors, LLDP and CDP the same links — that is the
  normal case and not the corner. The rule is unchanged: an entity or edge is
  live while any reference survives and a speaker may release only its own; the
  grain of "its own" is now the method. **No producer change and no snapshot
  migration**: a producer naming no instrumentation scope keys on its id alone,
  byte for byte as before, and the collection method now survives a restart
  instead of being rebuilt only when each producer next speaks. **The decoding
  needs no migration; the semantics did** — see the entry below, found by an
  independent review on the day this merged. The key encodes
  the producer's length rather than joining the two halves on a separator,
  because both are strings the producer chooses: a crafted `service.instance.id`
  could otherwise key identically to another speaker and release a reference it
  never declared, which is the one thing ADR 0019 exists to prevent. Two such
  holes were found by the test that pins the property, in two rounds, neither
  reasoned out first (#455)
- **A reference restored from a pre-speaker-key snapshot is releasable, and a
  parked edge keeps the method that asserted it.** Both found by an independent
  adversarial review on the day the speaker key merged, and both reproduced
  before being believed. A snapshot written before the key carried the collection
  method holds bare producer keys, so after an upgrade a producer retracting
  under one of its methods looked for a key nobody had written: it released
  nothing and **emitted nothing, silently**, leaving every embedded edge that
  existed at the upgrade — `runs_on`, `has_interface`, `bound_to`, `listens_on`,
  all of which carry a zero deadline — non-retractable by its own producer until
  its endpoints died. The blob now declares whether its keys carry the method, a
  reference restored without that declaration is marked legacy, and a producer
  releases its own legacy reference along with the method it names; one that
  merely named no method is never released by another's retraction, which would
  be the ADR 0019 violation in the other direction. Separately, an edge whose
  endpoints have not arrived parks and is committed by whichever observation
  delivers the missing endpoint, under a different scope — so `collected_by`
  named the method that merely completed its endpoints, and the asserting method
  could not retract. Measured: `collected_by = [host-iface]` on an edge asserted
  by `host-route`, whose retraction then emitted nothing. The reconciliation
  buffer is on by default, so both are the ordinary case rather than the corner
- `identity`, `attributes`, `asserted_by` and `collected_by` are now **always
  rendered** on an entity, and the value says which kind of empty it is: an
  **empty list** means asked and none — the documented case for a
  `network.endpoint`, which carries no descriptive attributes by design — while
  **null** means not rendered here, at compact verbosity or on an as-of read
  with no live references. The field is never absent. Measured on production
  before changing it: `attributes` was absent on 181 of 293 entities in one
  tenant and 211 of 241 in another, so a consumer indexing it crashed on the
  majority of entities while one defaulting it could not tell "none" from "not
  rendered". Same for `via_asserted_by` / `via_collected_by` on a neighbor. A
  test pins the three states, because the tool-contract golden records names and
  types and is blind to whether a field is rendered at all
- `klauspost/compress` v1.18.6 to v1.18.7, the one reserve left open at 0.20.0:
  the advisory was unreachable in source mode, and bumping it then would have
  meant shipping a stable that nothing had qualified. Both modules now scan
  clean of reachable advisories. One module-level finding remains and is not
  fixable by a bump: GO-2026-5932, `golang.org/x/crypto/openpgp` is unmaintained
  and unsafe by design. We require `x/crypto` through the MinIO client, for
  `argon2`, and never import `openpgp` — the remedy for that advisory is not
  using the package, which we do not

### Fixed

- **The snapshot discriminator was itself wrong, and only an upgrade could show
  it.** Deciding whether a restored liveness reference predates speaker keys was
  done by reading a declaration in the blob, which is correct for a blob written
  before the change and for one written after it — but not for one written
  *between* the two fixes of this cycle. Such a blob carries composite keys with
  no declaration, so its bare keys were taken for legacy ones, and a legacy
  reference is releasable by any speaker of its producer: one collection method
  could drop another's reference and retract an edge nobody had stopped
  asserting. A second discriminator now reads the keys themselves rather than
  trusting the declaration alone. Found by reading the bench session's upgrade
  plan, not the code — the bench had started on an empty data directory, which
  is precisely the path that hides this.
- **`monitors` propagated a monitored target's failure into the agent watching
  it.** The relation declared `ImpactToFrom`, which says a monitored host going
  down degrades its monitor. It does not: the agent is healthy and its reading
  is bad, which is a different fact. One unreachable target inflated the blast
  radius by the whole fleet that agent watches, and the error would have widened
  with every probe shipped — the agent session is building that lot now, which
  is what surfaced it. Its `To` was also `TypeHost` alone, while probes watch
  local listeners, remote endpoints and bare addresses too; those two fields
  turn out to be read by nothing (#494), so the entry was not constraining the
  graph, only describing it falsely, and had done so for three releases with no
  test able to notice. The new test pins the class rather than four values: a
  relation recording what something **observed** or **believes** is not a path a
  failure travels along.
- **A deletion's reason could contradict the sentence beside it.** The
  plain-language disappearance gloss took only `delete_source`, so every
  producer deletion read as "the producer reported this gone — it either sent an
  explicit delete or stopped listing the entity". An agent now reports
  deletions whose reason says it merely stopped *watching* a device that may
  well still be running; the producer's own term sat in `delete_reason`, beside
  a sentence asserting the opposite. The gloss is the field a consumer reads,
  which is the whole reason it exists. It now takes the reason, **quotes** it,
  and widens the reading rather than narrowing it — without interpreting the
  value, because the reason is an open enum in producer vocabulary and
  paraphrasing a word Toise does not define is how a reader ends up trusting the
  gloss over the producer's term.
- **The demonstration fixture contradicted the identity rule it exists to
  teach.** `internal/demo` keyed a route `{host.name, network.route.destination}`
  while the contract keys it `{host.id, route.destination, next_hop.ip}`, and
  carried the next hop as a *descriptive attribute* — so the scenario produced
  exactly the defect the three-key identity eliminates, a route entity whose
  next hop oscillates at poll cadence, and `docs/demo/scenario.md` documented
  that as expected. The host was keyed on `host.name` and the interface on the
  retired `interface.name` spelling, same cause: the route identity gained the
  next hop in September and the fixture never followed. Nothing could notice,
  because the scenario drives the engine directly and never passes through the
  conformance kit. Found by a consumer session **running** it. The gateway change
  is now a deletion and a creation in one batch sharing a `commit_seq`; a new
  step changes the same route's `metric`, which is descriptive, so the entity
  survives — the two together are the identity rule in four events. The process
  deletion now cascades its `runs_on` edge instead of pre-retracting it, which
  is both what a producer does and the fixture's only cascade, and the route
  hangs off its host by `has_route`, which the contract always required and the
  fixture never had.

- The conformance kit now **rejects** a MAC that is not in the normative
  rendering, wherever it appears — a neighbour's identity, the `mac:` rung of a
  `network.device.id`, a relationship target's identity, and the descriptive
  `mac` of an interface, which a consumer joins telemetry on. Not an advisory,
  for the reason that made `host.id` non-advisory: the failure is silent and
  permanent. The test is positive rather than a list of wrong forms, since there
  is exactly one right rendering, and the other rungs of a device id (serial,
  engine, name) are deliberately not judged against it. Measured safe to enable
  by the operating session before turning it on: no `network.device` exists in
  production at all, and every MAC that does exist — 54 interface attributes
  across the three tenants — is already canonical, so this is a lint and not a
  re-keying migration (#459)
- The MAC rendering is now normative and the same everywhere: IEEE RA
  hexadecimal, uppercase with hyphens (`AA-BB-CC-DD-EE-FF`), which is the form
  semconv requires for `host.mac`. The contract had never stated one, so the
  `network.neighbor` identity line copied a lowercase-colon example from the
  interface attribute table while the producer renders the upstream form
  everywhere — and a MAC is exactly the value a `same_as` belief joins on when
  SNMP later names the device a neighbour was first seen as. Two renderings of
  six bytes are two entities under exact identity: the join silently finds
  nothing and the duplicate surfaces months later. Caught by the producer
  session re-reading the contract before implementing it
- Removal by absence is now scoped per **collection method**, not per producer:
  the reconciler's diff key gains the instrumentation scope. One agent running
  several collectors had them delete each other's edges — measured on a bench as
  a `bound_to` flipping every one to three minutes between a host's interface
  and the same interface polled over SNMP, and as relations retracted for 120 s
  after every restart, because one method's first cycle looked like a partial
  array for all of them. It is the third spelling of one key: keyed by entity
  alone, a producer that merely mentioned an entity deleted another producer's
  edges (#396); keyed by producer, a producer's own methods deleted each other
  (#455). A producer now emits the complete set **per method**, which is what
  each method observes anyway, instead of assembling a union across collectors —
  and must not cache one, since re-asserting after a restart what a method said
  last refreshes a liveness deadline on an observation that never happened
- The mapping document keyed a `network.route` on `{network.device.id,
  route.destination}` and listed the next hop as a descriptive attribute, while
  the producer contract keys it on the next hop too and says why: RFC 2096
  indexes on it, and without it a host with two uplinks collapses its two
  default routes into one entity whose gateway oscillates at poll cadence,
  which reads downstream as a topology change that never happened. Both
  documents were readable, one was wrong, and a producer that followed the wrong
  one built that oscillation. A test now fails on an identity key set no
  document declares, which is what two documents disagreeing looks like
- `find_path` no longer walks through an observed `network.endpoint`. The
  endpoint is declared in one pair only, as the target of `depends_on`, and
  nothing leaves it, so every transit entered by an inbound dependency and left
  by another one reversed: two machines that dial the same store, resolver or
  upstream API were rendered as connected. A terminal entity may be reached, and
  may be the start, but may only be left by an edge it is the source of — the
  test is the edge direction, not the type. When the search then fails, the
  answer names the shared endpoints both ends depend on (`convergences`,
  `convergence_total`, `convergence_note`) rather than denying the link and
  burying the only useful fact. `impact_of` was never affected; `get_neighbors`
  is unchanged, since it claims adjacency and not a route (#442)

### Security

- **An operator can declare that TLS is terminated upstream, and the declaration
  is published as one.** `tls_terminated_upstream` suppresses the `no_tls`
  exposure condition on a non-loopback listener, **never** `no_auth`, and never
  touches log shipping. It exists because the exposed-listener check reads the
  address the process binds and that is the whole of what it can see — not the
  port publication, not the network namespace, not where TLS ends. **Our own
  container image binds `0.0.0.0` by default**, so the condition was permanently
  true on every containerised deployment behind a terminating proxy, which is the
  deployment we recommend, and the alert rule documented in this same release
  would have fired forever. Found on a customer install the day before the cut,
  by the session upgrading it, from two startup lines it reported verbatim
  instead of interpreting. A control that is always on is a control nobody reads
  — the same failure the gauge was added to fix, wearing a louder coat. The claim
  is exported as `toise_config_declaration{declaration}`, published as 0 **or** 1
  always: a setting whose only effect is to quiet a control has to leave a trace,
  otherwise an instance reporting nothing because nothing is exposed and one
  reporting nothing because someone said so are the same scrape. The documented
  rules gain one on the declaration changing, and one on `no_auth` alone — a
  listener that requires no authentication is not the same event as one serving
  plaintext behind a proxy, and merging them is how the sharper gets acknowledged
  with the duller (#464)
  The guide also states what a configuration-management role must derive the
  declaration from, because the first consumer of the setting was encoding it into
  an Ansible role the day it landed and would have derived it from the presence of
  TLS material alone. "The proxy holds certificates" and "these listeners are
  unreachable without the proxy" are different statements, and a host can satisfy
  the first while publishing its ports to `0.0.0.0`. A declaration that is wrong
  **and automatic** is worse than a wrong one typed by hand: nobody asserted it,
  so nobody re-reads it.
- **`/readyz` says whether, not why.** It is deliberately unauthenticated — a load
  balancer and an orchestrator must reach it without credentials, which is the
  whole point of it existing — so everything it writes, it writes to strangers.
  It returned the reason, and in this server the reason is the failing **tenant's
  identifier** plus the storage engine's error text: an anonymous caller learned a
  customer name and an internal failure mode, exactly when nobody was watching
  the instance. The status code is the probe's contract; the body now points at
  where the reason is, and the reason goes to the log on every **transition** —
  with a line when it recovers, which is the one an operator waits for — so a
  probe polled every few seconds does not flood it. Found because a deployment
  session asked whether `/healthz` and `/readyz` should be closed off like
  `/metrics`; the answer for `/healthz` is no, and for `/readyz` it was no only
  once it stopped saying this. A test pins each leaked substring against the real
  shape of the error rather than a placeholder, which a generic "store down"
  would have let pass.
- The exposed-listener warning now names **what is actually missing** and advises
  only that. It read "auth and/or TLS are off" and recommended setting both while
  reporting `auth:true` in its own fields, so an operator who had done half the
  work was told to do it again by a line that was never wrong and never useful.
- Insecure configuration is now a metric, not only a startup line:
  `toise_insecure_config{surface,addr,reason}` names each condition and
  `toise_insecure_config_conditions` counts them, published even when zero so an
  alert on `> 0` needs no series to exist first, with
  `toise_insecure_config_last_check_timestamp_seconds` beside it because a zero
  total proves only that something wrote a zero while a fresh timestamp proves
  the list was walked — and because a vanished series makes a `> 0` rule go
  quiet rather than fire, which needs a presence rule next to it (documented).
  Covers both an exposed listener
  with auth or TLS off and unencrypted log shipping, from one list that also
  feeds the warnings, so the two can never disagree. A WARN at boot is read
  once, by nobody: three of these conditions were true, correctly logged and
  unread, in a production log for months.
- The server now warns at startup when log shipping is unencrypted to a
  non-loopback endpoint, and says whether that endpoint is a public address. A
  segment is the tenant's whole event log verbatim; `log_shipping_s3_use_ssl`
  defaults to `true`, and turning it off is the one shipping misconfiguration
  that never shows up as a failure — the segments arrive exactly as asked.

## [0.20.0] - 2026-10-12

**The release that closes twenty security advisories reachable from our own code,
and makes a read surface able to enumerate.** Every binary published before this
one was compiled against a standard library with known `net/http` and
`html/template` advisories: the exposure is in the artefacts already deployed,
not in a future build, so this is an upgrade rather than a choice.

The functional headline is narrower and was measured by a consumer: a tenant
holding 236 entities of one type could retrieve 200, and the remaining 36 were
unreachable by any sequence of calls — the answer named what it was withholding
and offered no way to obtain it. The list tools page now, ordered by a handle
every replica computes identically, so a page sequence survives a failover.

The rest came from three consumers reading production and one producer session
reading its own code. Four of the items below exist because someone measured
something I had asserted, and two of my own items were withdrawn the same way.

### Security

- **Twenty advisories reachable from our code are closed.** `govulncheck`
  reported twenty vulnerabilities reachable **from our own call paths** — not
  merely present in the module graph: six in `net/http`, three in
  `html/template`, others in the standard library of go1.26.5, five in
  `golang.org/x/net` v0.55.0 and two in `google.golang.org/grpc` v1.82.1. The
  `go` directive now requires **1.26.9**, `x/net` moves to **v0.60.0** and grpc
  to **v1.83.2** in both modules; both now report zero reachable
  vulnerabilities.

  **The exposure was in the artefacts, not in a future build:** the release
  workflow compiled at 1.26.5, so every binary published before this release
  carries the vulnerable standard library. **Upgrade rather than wait.**

  grpc **v1.83.2** and not the v1.83.1 one advisory named: that version left
  `GO-2026-6443` standing — a server panic on a missing `authority` or `Host`
  header, reachable through the OTLP ingest receiver, which is the one surface a
  stranger can reach.

### Added
- **The list tools can be paged, so nothing is unreachable any more.** `after` /
  `next_cursor` on `find_entities` and `get_neighbors`, plus a `truncation`
  sentence beside the boolean. Measured on a live tenant: `describe_schema`
  reported 236 `network.endpoint` and `find_entities` could return 200 — the
  remaining 36 were unreachable by any sequence of calls, and that type carries
  no attributes, so there was not even a filter to slice on. An answer declared
  what it was withholding and offered no way to obtain it. Pages are ordered by
  `identity_fingerprint` (replica-identical, unmoved by re-minting), and
  neighbours by depth then fingerprint so the closest still come first. **Not an
  offset**: over a live projection an offset silently skips and repeats. (#432)
- **Filter changes by attribute, as the event saw it.** `match` on
  `recent_changes` and `recentChanges`, applied before the page bound. The
  attribute is tested against the entity **as the event recorded it**, not
  against the live graph: an entity deleted during the window is gone from the
  projection, and in an incident its changes are the ones worth looking at — so
  an entity that dies mid-window still matches on the attribute it died with.
  That also removes the store-format change this feature was priced at. Relation
  changes carry no entity and are excluded while the filter is set, and the tool
  says so. Costs decoding, like the scope filter. (#380)
- **Expanding a folded owner gives kinds, not children.** Three levels instead of
  two: owner, then one node per child type with its count, then the things. A
  switch with twelve ports opens to `12 network.interface` and then to the ports,
  costing a click and losing nothing; a host with 357 services opens to
  `357 service.instance` and stops there until the reader narrows it. Past 60 of
  one kind, opening is refused with a line saying to use the attribute filter —
  drawing them rebuilds the hairball the fold exists to escape. Measured at two
  customers: 367 entities to 3 drawn nodes and 548 to 6, because 97% of their
  relations are a single `runs_on`. (#392)
- **GraphQL answers are no longer a mute source.** `graphScope` now reports
  freshness (`newestEvent`, read from the journal — when a producer last spoke —
  not from when the projection was rebuilt) and accepts `asOf`, under which the
  counts come from the folded graph rather than the live one. `Entity` gained
  `assertedBy` and `collectedBy`, which GraphQL had never carried in any form.
  A source that cannot declare its own scope and freshness loses an arbitration
  by default, and GraphQL consumers were holding one. A test now asserts the
  invariant the issue named: both surfaces report the same numbers for the same
  question at the same instant. (#359, #394)
- **An entity names the collection methods asserting it**, not only the
  producers: `collected_by` beside `asserted_by`. `asserted_by` is who sends it,
  at the resource grain the reference counting is keyed on; `collected_by` is how
  it was gathered, which is the grain the producer contract makes normative and
  the one a producer debugs in. An entity seen by both `snmp-route` and
  `snmp-lldp` is a different situation from one seen by `snmp-route` from two
  agents, and the two were indistinguishable. (#394)
- **A change names the collection method that observed it.** `scope` on every
  change event, on both surfaces, plus a `scope` filter on `recent_changes` /
  `recentChanges`. The producer contract puts provenance on the instrumentation
  scope — one per collection method — and no read surface could reach it, so
  "which of my collectors is losing its entities" was unanswerable: 1312
  liveness expirations in twelve hours with no way to attribute them. **On a
  liveness expiry the scope names the collector that stopped speaking**, not an
  author of the deletion: the scope is remembered on the liveness reference and
  read back when it lapses, because Toise authors that event. The filter is
  applied before the page bound, not on the bounded page — and it costs decoding,
  because the scope is not in the time index. (#394)
- **A change page says which end it holds.** `ChangeConnection` now declares
  `order` (`OLDEST_FIRST` / `NEWEST_FIRST`) plus `holdsNewest` and
  `holdsOldest`. The two change pages run in opposite directions while sharing
  one type — `entityHistory` oldest-first, `recentChanges` newest-first — and
  nothing said which. `pageInfo.hasNextPage` answers "is there more"; these
  answer "is the newest event in what I am holding", which is the question a
  reader acts on. A reader who asked for a generous history page and took the
  last edge believed they held the newest event while holding one days old.
  (#366)

- **A commit groups its events, and says so.** Every change event now carries
  `commit_seq` (`commitSeq` on GraphQL): the events of one producer observation
  share it, and events from different commits do not. A gateway change is
  deliberately a route deleted plus a route created, and the engine committed
  both in one durable append while telling no one — so every consumer had to
  re-invent the pairing with its own tolerance window, and `recorded_at` is set
  per event, so not even equality on it was guaranteed to hold within a commit.
  Pair on equality now, with no window. Toise still does not say *what* the
  pairing means: that a route moved is the consumer's conclusion, not the
  engine's (ADR 0022). Absent on events written before the field, where absence
  means unknown rather than a commit of its own. (#407)

<!-- Add new changes here under Added / Changed / Deprecated / Removed / Fixed / Security as the project evolves. -->

### Fixed

- **Paging no longer costs what it saved.** The first cut of the paged list
  tools sorted by recomputing each entity's fingerprint inside the comparator,
  which runs O(n log n) times over a hash that allocates: the bench gate
  measured +1209% on time and +27624% on allocations. The ordering keys are now
  read from the projection's hash index and the page is cut inside the
  projection, so only the page is materialized. Against the pre-paging
  baseline, time is at parity and memory is down 53%.
- **The vocabulary is checked against the registry.** The contract and the code
  had disagreed three times in one week, each costing a wrong answer given to a
  producer — including a relation type the contract called unregistered that had
  been registered for four versions. A test now fails on a registered entity
  type that no data-model document gives an identity for, with a positive
  control so it cannot pass by reading nothing.

### Documentation

- **The export size cap is declared, and the no-split rule is corrected.**
  Producers were told to emit a full snapshot "as one OTLP export" with no
  mention of the 4 MiB cap, past which an export is refused **whole** — an
  instruction unreachable for a 5,000-host estate. And the only way out was
  forbidden too strongly: a partial snapshot does **not** read as entity
  deletes. Removal by absence is scoped to one entity's own relationship array,
  so an omitted entity is not deleted at all. Splitting is safe **between**
  entities, never within one, and every part must land within the shortest
  declared interval in the batch.
- **The Go toolchain requirement states 1.26.9 and why**, so a reader building
  from source does not reproduce the exposure this release closes.

### Changed

- **The CI workflows read the Go version from `go.mod`** instead of pinning it
  four times. Three said 1.26.5 while the bench said 1.26.4: what was measured
  was not what was built. One source now, so the drift cannot recur.

- **The governance keys Toise invented left the `entity.*` namespace.** They are
  now `senhub.owner.team`, `senhub.owner.contact`, `senhub.location.site` /
  `.datacenter` / `.rack` / `.room`, `senhub.lifecycle.status` and
  `senhub.label.<key>`; the network device role is `senhub.device.role`. The
  semconv naming rule is explicit that an existing OpenTelemetry namespace must
  not be used as a prefix for application-specific keys, and `entity.*` is the
  entity-events convention's own. `entity.id`, `entity.type`, `entity.state`,
  `entity.relationships` and the event names come from that convention and are
  unchanged.

  **Nothing is rejected and nothing is rewritten.** These are descriptive
  attributes, so the engine kept whatever producers sent (ADR 0022) and the
  `entity.*` values already in a graph are still there and still readable. No
  entity is re-minted, these never having been identity. `describe_schema` now
  lists each key's previous spellings in a `was` field, because a consumer
  filtering over history needs the key to find as well as the key to use.

  A producer migrates by emitting the new spelling. Done before 1.0 rather than
  after: had upstream later defined `entity.owner.team` with other semantics,
  field data would have meant two things at once with nothing to separate them.

## [0.19.0] - 2026-10-05

**The release that closes two gaps 0.18.0 left, both found by consumers running it
in production.** `display_name` arrived in 0.18.0 as the readable name every
consumer needs, and three of the fourteen entity types never got one. Separately, on
a server carrying several tenants, the ingest counters could say that something had
been refused and not whose. Both are fixed, and the first comes with the test that
keeps it from happening to the next type added.

Drop-in: no wire-contract break, no data migration. A 0.18 deployment upgrades in
place.

**If you read the ingest metrics, read the `Changed` section.** Aggregating
`toise_ingest_records_total` now returns one series per tenant where it returned one
line.

### Fixed

- **`display_name` is absent on no type by accident.** It was empty on
  `network.address`, `db` and `network.segment`: measured 0 of 60 and 0 of 10 on the
  first two in a production tenant, with `identity_fingerprint` present on all of
  them. An address now renders its own value, which is what a human says for it and
  what `network.endpoint` already did when composing an address:port out of its
  identity. A database composes its technology and where it answers —
  `postgresql@10.0.0.5:5432` — because `db.instance.id` is a PostgreSQL
  `system_identifier` or a MySQL `server_uuid`, correct as a key and unreadable as a
  name. A segment **declares that it has none**, its id being an assigned opaque
  value that reads no better than the identity, with no producer emitting a name to
  compose from yet.

  The omission was invisible because the test suite asserted hand-written cases and
  nothing enumerated the registry, so a type added after the table was written
  inherited no name and no failing test. A registry test now requires every type to
  carry a name, to compose one, or to declare that it has none **with the reason**.
  Having no display name is a decision that is written down; it is no longer
  something that can happen by omission.

- **An ingest rejection names its tenant.** One OTLP stream can carry several
  tenants through the `tenant.id` resource attribute, and the per-record counters
  were export-wide totals, so on a shared server a non-zero rejection count could
  not be attributed. The counters now tally per `ResourceLogs`, where the tenant is
  resolved, and a tenant's three result series are created at zero the first time it
  is seen: a missing series and a zero series do not mean the same thing to whoever
  reads them, and only one of them is an answer. The warning logged on a rejection
  carries the tenant beside the first error, since it logs one error per batch and a
  tenant whose records were all refused was invisible whenever another tenant's
  error came first.

  Two counters stay unlabeled on purpose. `toise_ingest_exports_total` counts
  requests, and a request is not per-tenant — one rejected before tenant resolution
  has none at all. `toise_ingest_tenant_rejections_total` counts ids that **failed**
  validation, and on an open server that value is caller-supplied: labeling it would
  hand an unauthenticated caller a way to mint unbounded series.

### Changed

- **`toise_ingest_records_total`, `toise_ingest_unknown_type_records_total` and
  `toise_ingest_attr_values_dropped_total` carry a `tenant` label.** A query that
  returned one line now returns one series per tenant; sum without the label to keep
  the previous shape. Cardinality is bounded by the tenant count, which is already
  the unit of the existing `toise_tenants_open` and `toise_tenants_quarantined`
  gauges.

- **A consumer that composed its own name for `network.address` or `db` will stop
  doing so.** Those two types returned an empty `display_name` in 0.18.0 and now
  return one. This is an appearance rather than a mutation — no value that was
  already served has moved — but a fallback of the form "if empty, compose it
  myself" stops firing for them, and labels change on that day if the fallback
  produced a different form.

### Documentation

- **The relay provenance set names the first *participating* hop, not the first.**
  "First relay wins" assumed every hop implements the convention; a hop that does not
  take part leaves no trace, so the next participating hop stamps itself and the
  value names the wrong relay. The guarantee is reduced rather than patched, because
  the gap cannot be closed from inside the convention: a participating hop cannot
  observe a non-participating one, and an ordered chain has the same gap. The
  amendment is kept byte-identical to
  [semconv#4024](https://github.com/open-telemetry/semantic-conventions/issues/4024).
  A reader also gets guidance the rule never gave: a **partial** set is read as an
  absence, and the key that is present is not a join key.

## [0.18.0] - 2026-09-30

**The release that makes the graph legible.** 0.17.0 set out to say what an answer
is worth; this one makes the answer readable. An entity now carries a name meant to
be shown, the compact label carries it too, the example viz folds a hairball into a
shape a person can take in, and the links it computes are drawn instead of hidden.
Four of the six items below come from consumer feedback on answers that were correct
but hard to read.

The fifth is the same principle applied to correctness rather than to reading: an
edge was being reported gone by a producer that had never asserted it, about a
hundred and fifty times a day on the one relation joining two machines. An answer
that stays consistent with itself is the thread running from 0.17.0 through here.

**If you consume entity labels, read the `Changed` section.** A label now contains
a value that drifts, so anything grouping or joining on one must move to
`identity_fingerprint`.

### Added

- **Both spellings of the interface name are accepted.** senhub-agent 0.6.0 moves
  its identifying key from `interface.name` to `network.interface.name`, the
  semantic-convention spelling (release candidate since semconv v1.44.0). The two
  are **different identities**, so an interface is re-minted once when its
  producer migrates — the old entity expires by liveness, the new one appears.
  Expected, and it happens once.

  Toise accepts both as telemetry join keys (`telemetry_keys`) and as display
  names, for as long as the retention window still holds pre-migration
  observations. Dropping the old spelling on the day the new one lands would
  blind the pivot to metrics for every interface observed before the migration,
  which is the whole point of keeping a history. A test pins that the two remain
  **distinct** identities: merging them would be the silent merge exact identity
  exists to forbid.

  The producer contract and the OTel mapping are updated to the new key.

- **A readable name has its own field.** Entities now carry `display_name`
  (MCP, omitted when empty) and `displayName` (GraphQL) beside
  `identityFingerprint`. Render it as-is: it is the value meant to be shown on
  its own.

  The label change below fixed scanning but left one string doing two jobs, and
  `host web01 host.id=6ccc0dcc-…` is wrong for a screen that wants `web01`.
  A caller therefore still had two bad paths — split a string documented as not
  parseable, or dig into attributes for `host.name` and end up keying on a value
  that drifts. That second path is how a consumer came to group flapping
  entities by name, which silently splits one flapping entity into two calm ones
  the moment a machine is renamed: a real flap that stops being visible rather
  than erroring.

  There are now three values with three jobs — `identityFingerprint` to match
  on, `display_name` to show, the label to scan — and none invites another's
  use. A display name is never a key: a rename moves it and leaves the
  fingerprint byte-identical, which both surfaces pin with a test.

  Two properties a consumer should know before building on it. **The field
  always answers when a name exists**, including for an entity identified by its
  own name — a caller never needs a fallback branch, and it is the *label* that
  drops the duplicate rather than the field. And **a name that has to be
  composed is composed here**: a `network.endpoint` reads `10.0.0.5:5432`, with
  an IPv6 literal bracketed so the port stays legible. That is the point of the
  field — every consumer needs a readable name, so every consumer would
  otherwise write its own composition, and two products would show the same
  thing under two names. A `service.listener` is the deliberate exception: its
  identity is one string carrying a host uuid and nothing observed on it reads
  better, so the field is empty rather than dressed up.

### Changed

- **An entity label now carries the name the graph already held.** Labels were built
  from identifying attributes alone, so in `verbosity: compact` — the mode that
  exists to scan many entities cheaply — hosts rendered as `host host.id=<uuid>` and
  never `web01`, and containers as sixty-four hex characters and never
  `ping-probe`. `host.name` was present on every host and `container.name` on every
  container: the names were in the data and absent from the rendering, and the
  cheap-scan mode was precisely the one that hid them. An ops consumer auditing the
  fleet found hosts hard to recognise in that mode, although the graph held their
  names.

  A label now reads `host web01 host.id=<uuid>`. The identity stays in full;
  the name leads because that is what a reader reaches first. `model.DisplayName`
  is one shared source for the MCP, GraphQL and debug-UI labels, which were three
  parallel implementations free to drift. An entity whose identity is already
  legible — one identified by `host.name` — keeps a byte-identical label.

  **If you consume labels, read this.** A label is a compact human-readable
  identifier, not a parseable structure and never a key: it now contains a value
  that drifts, so a rename changes it, where before it did not. Anything that
  groups, joins or matches on a label must move to `identity_fingerprint`, which is
  returned beside it, is identical across replicas, survives re-minting, and does
  not move when a thing is renamed. Code that grouped by label across incarnations
  should move to the fingerprint now.

- **The `graph-viz` example folds children into their owner by default.** Feedback
  on the deployed viz was that it read as thin and crowded. Measured on a live bench
  before changing anything: 546 entities and 548 relations, of which 264
  `service.instance`, 168 `network.interface` and 41 `service.listener` — and **478
  of 546, 88%, are the child of a single owner**.

  Thinness was a symptom of density, not a style problem: edges are drawn thin and
  faint precisely to survive a hairball, so thickening them on 546 nodes makes it
  worse. Density had to fall first. An interface belongs to a device, a service runs
  on a host, a route belongs to a machine; folding walks that ownership chain
  **transitively** and draws only the head owner. On the same live graph: 546
  entities to 48 drawn nodes, 11.4x, with 500 of 548 relations absorbed, no child
  claimed by two owners and no cyclic chain.

  **Nothing is lost.** Double-click opens an owner — single click already selects
  and fills the panel, so it could not be reused. A folded owner carries a badge
  saying how many of what it holds, and the counter names the folded total, so the
  reduction is legible rather than silent. On a client graph of 367 nodes the same
  change draws 3.

  The surface is **English-only**, stated in its header: it is used for
  demonstrations outside France.

### Fixed

- **One producer could retract another producer's edge.** Entity liveness has
  been reference-counted per producer since ADR 0019 — an entity stays live
  while any producer asserts it. Edges were not: a single reference per edge,
  and any removal deleted it outright. The two halves of multi-producer handling
  disagreed.

  The consequence showed up wherever an entity is shared. Several producers emit the
  same `network.address` because they reference it as a gateway; only the one that
  owns the interface carries the `bound_to` descriptor. Every other emission arrived
  with no descriptor for that entity, the reconciler read the absence as a
  retraction, and the edge was removed — then re-asserted by its owner, then removed
  again. Measured on a bench: the edge joining the gateway to the interface that
  holds it was asserted and retracted **about 156 times a day**, each removal
  reported as `delete_source=producer`, accurate as to the cause but misleading,
  since that producer had never asserted the edge.

  Edges are now reference-counted per producer exactly as entities are. An
  edge survives while any producer asserts it and is removed when the last
  reference goes, whether released explicitly or lapsed by interval. The
  embedded-relationship reconciler keys its assertion set by producer **and**
  entity, so a producer diffs only against what it itself last said.

  Two behaviour changes worth knowing. An edge asserted by two producers now
  survives one of them dropping it — that is the point, and it is a change.
  And a producer that merely references a shared entity no longer disturbs
  anything on it. Endpoint death is unchanged: a deleted entity still cascades
  every incident edge, whoever asserted them.

  Liveness snapshots written by earlier builds restore unchanged: their single
  per-edge deadline becomes the anonymous producer's reference, and the first
  re-assertion by a named producer adds its own alongside.

- **The viz showed no link where a link existed.** Reported by an operator who saw
  no relation between a gateway and a dashboard it talks to. The link was there: two
  toggles were off by default, and **both produce a canvas indistinguishable from a
  graph with no relations at all** — so "I see no links" and "there are no links"
  looked identical, with nothing to tell the reader which one they were looking at.

  The derived overlay is now **on by default**, opt-out instead of opt-in. The
  engine stores facts only and never merges by heuristic (ADR 0022), so an IP
  carried as a plain attribute — a listener's bind address, an endpoint's
  `server.address` — is not linked to the `network.address` entity for that IP.
  Toise resolves that join at read time and deliberately never writes it back as an
  edge (ADR 0032), so the overlay is often the only thing joining the two halves of
  a real chain. Defaulting a traversal off in a graph defeats the reason for having
  one.

  And a hidden thing no longer reads as an absent thing: with edges off, the
  relations are still laid out and painted transparent, and the counter now says so
  in the warning colour instead of showing a number beside an empty canvas.

## [0.17.1] - 2026-09-22

**The release that a week of field use wrote.** Every item here was found in field
use rather than in review: a client hanging on connect behind a proxy, a filter
answering zero where it should have resolved, a timeline that did not show an
entity's earlier incarnations. Each makes an answer more dependable, which is what
0.17.0 set out to do, so they ship in a patch rather than waiting for a feature.

### Fixed

- **The MCP stream declares itself unbuffered.** The transport's listening stream is
  a `GET` that never ends. A reverse proxy buffering by default — nginx does — holds
  it until its buffer fills, so a spec-conforming client never receives the response
  headers and hangs on connect, while `POST`s sail through because they finish. The
  failure is intermittent, so it is easily mistaken for a network problem at the
  client's site. The server now sets `X-Accel-Buffering: no`, so an instance is
  sound behind a proxy nobody configured for it — at a customer, behind their own
  reverse proxy, no one will come and set `proxy_buffering off`.

- **The `relations` filter accepts the three handle forms.** An identity fingerprint
  in `relations(filter: {fromId, toId})` matched nothing and answered `totalCount:
  0` — an empty result on a surface 0.17.0 meant to cover. It resolves handles now,
  and an unresolvable one answers empty.

- **`entity_history` states what it does not cover.** History is keyed by the
  node-local id, so an entity re-minted after the resurrection window starts a fresh
  timeline. An entity that flapped nine times in sixty-three hours showed only its
  latest incarnation's three events, which hid the flapping. A timeline opening on a
  creation now says that earlier incarnations live under another id, and points at
  `recent_changes` with `from`/`to`. **The index that would genuinely span
  incarnations is a storage change and is not in this release**; this makes the
  answer honest, not complete.

- **`recentChanges` takes `from`/`to` on GraphQL too.** The MCP tool has had it;
  the schema offered only a duration, while our own guidance says a wide window
  plus a page size keeps the newest changes and silently drops older ones — so
  the surface could not ask the question it warns you to ask. The `window`
  default moves from the signature into the resolver, which is what lets
  supplying it be told apart from omitting it; naming a window both ways is now
  an error instead of a silent preference.

- **The `resolution` block names the right quantity.** It reports the producers'
  *declared liveness interval*, which is deliberately padded above their real
  reporting cadence — in production it announces `30m` where observations
  arrive under a minute. The value was never wrong as a bound; the label called
  it a cadence, which invited reading a conservative ceiling as a measurement.
  It now says upper bound, and says it never under-states.

## [0.17.0] - 2026-09-21

**The release that says what its answers are worth.** Two observations from the
field, both of the same shape: an answer handed back a value that looked more solid
than it was. An entity id, opaque and durable-looking, resolved to nothing after a
failover. A nanosecond timestamp, exact-looking, could be read as ordering two
events that its producer's cadence could not distinguish. Neither value was wrong;
both were presented without the one thing needed to use them safely. This release
publishes what Toise already knew in both cases. Contract delta is additive — new
fields, an existing argument accepting more forms; no data migration, and every
existing call keeps working unchanged.

### Added

- **The identity fingerprint is the consumer's handle** (#368, #369,
  [ADR 0035](docs/architecture/adr/0035-entity-handles-fingerprint-is-the-reference.md)).
  An entity id is minted locally by each replica and re-minted when an entity
  returns after the resurrection window, so a consumer that carries one across
  a failover or an outage resolves nothing — and, being opaque, the id cannot
  warn its holder. Until now the cost was paid in prose: the MCP instructions
  told every consumer never to carry an id between investigations. The
  deterministic name already existed and was already load-bearing — 0.16.0
  keyed operator annotations on it (#349) precisely because ids do not survive
  — it was simply never exposed. Every entity now carries
  `identity_fingerprint` (`identityFingerprint` on GraphQL), identical on every
  node because it derives from the identifying attributes alone, and every
  read surface that accepts an entity id accepts a fingerprint instead. The id
  stays, in every answer and in the event log, documented as what it is: local
  to the answering node, scoped to one incarnation.

- **Reach an entity by the identity you already hold** (#370). Answering a
  question about a known host took two calls: `find_entities` to trade
  `host.id` for an entity id, then the real question. That round trip is what
  teaches a consumer to cache the id — the one value it must not keep. The
  handle argument now also accepts the identity written inline,
  `type:key=value`, comma-separated for a multi-key identity
  (`service.listener:service.endpoint=h1:80/tcp,network.transport=tcp`). No
  tool and no query grows a second parameter: the three forms cannot be
  confused, since a logical id carries no colon, a fingerprint a colon and no
  `=`, an identity both. Matching stays exact (ADR 0018) — a subset of the
  identifying attributes is a different identity, never a tolerant match.

- **Answers state the resolution of their own timestamps** (#373). `event_time` is
  when a producer *observed* a fact, never when the fact became true, and a consumer
  cannot know that producer's cadence — so it reads a nanosecond timestamp as exact
  and draws conclusions from gaps that mean nothing. A 47-second gap between two
  observations under a 30-second cadence, for example, says little about which came
  first. The cadence was already known — the engine keeps each producer's declared
  interval to arm the liveness backstop (ADR 0019) — and is now published:
  `get_entity` and `entity_history` carry a `resolution` block, GraphQL exposes
  `Entity.resolution`. It states the coarsest interval among the producers
  referencing the entity, because a faster second producer does not make the slower
  one's observations finer, and it is **absent rather than approximate** when no
  live producer declares one. It ships as a sentence and not only a number, for the
  reason `delete_source` got its gloss in 0.14.0: a bare duration beside nanosecond
  timestamps invites the very misreading it exists to prevent.

### Performance

- **The identity hash costs one allocation instead of seven.** Exposing the
  fingerprint on every rendered entity made the benchmark gate fire —
  `find_entities` allocated +173% on a 200-entity page. The canonical bytes are
  now built on the stack, sorted without reflection, and scalar values appended
  without a temporary string. The gain is not only the new call site: this hash
  runs on the ingest path too, once per observation, where it had never been
  measured.

### Fixed

- **The identity hash encoding is frozen by a test.** It is *stored* — it keys
  the live and tombstone indexes and is what operator annotations live under —
  yet every test checked only determinism and distinctness, so a changed
  encoding would have passed CI and orphaned every annotation on upgrade. The
  golden values come from the encoding as it shipped; a change to them is a
  migration, not a new golden.

- **Documentation that had drifted from the code.** The GraphQL `Entity` docstring
  and its `id` field both said the id survives identity changes. That stopped being
  true when ADR 0018 removed tolerant matching: a changed identifying attribute is
  now a different entity with a different id.

- **`make fmt` no longer rewrites generated files.** goimports regrouped the
  protobuf output's imports on every run, dirtying a file `make proto` rewrites
  identically — noise in every diff. The target now skips files carrying the
  standard `Code generated ... DO NOT EDIT.` header, so a future generator is
  covered without editing the rule again.

## [0.16.0] - 2026-09-01

**The release that keeps its promises at scale.** The scale campaign measured a
10,000-host estate and found the flagship read paying seconds for its noise; the
consumer surveys settled response-level provenance as the blocker to trust; and a
rolling-upgrade check showed that operator annotations stayed local to the node they
were written on. This release makes the existing promises hold: the incident window
answers in milliseconds at fleet scale, every answer declares its own scope and
freshness, the operator overlay survives replicas and re-minted ids, and three
ceilings that were hard-coded constants become configuration. Contract delta is
additive (one `graph` object on the read tools); no data migration — old annotation
rows migrate on first touch, untagged time-index entries age out through retention.

### Performance

- **Change reads skip what they exclude** (#352). "What changed in the last
  hour" at 10,000 hosts took 7.5 seconds on both `recent_changes` and
  `graph_diff` — the cost was classifying millions of heartbeats one random
  lookup and proto decode at a time, only to drop them. Each time-index entry
  now carries a one-byte tag (change type plus the relation's structural flag),
  so readers that exclude heartbeats — or filter by kind or change type — skip
  an entry from the tag alone and touch the primary record only for events they
  keep. Measured on the same 311,750-entity estate: a window holding 380,000
  heartbeats and nothing else answers in **21 ms** on `recent_changes` (7,612 ms
  before, `heartbeats_excluded` still exact) and **17 ms** on `graph_diff`
  (7,562 ms before). A window of 611,750 real changes still costs seconds —
  that is the answer being large, which is the principle: cost follows the
  answer, not the noise. Pre-existing entries carry no tag; readers fall back
  to resolving them, exactly the cost every entry paid before, and retention
  ages the untagged format out on its own.

### Added

- **Every MCP read answer declares its own scope and freshness** (#356). Three
  operator agents converged independently on the same blocker: a source that
  does not state its own coverage and freshness cannot enter an arbitration
  between disagreeing sources — it gets hand-verified once, then bypassed.
  Every read tool's answer now carries a `graph` block: entity and relation
  counts of the graph that answered, the newest event time in the tenant's log,
  the oldest instant still answerable (the prune horizon), and the `as_of` when
  the answer reads a past instant. Freshness dates the **log**, not the
  projection, deliberately: a live graph over a stale log means the producers
  stopped talking, and that is a finding the reader must see. An `as_of` fold
  reports the folded counts, not the present's. The instructions' coverage
  paragraph now points at the block, above all for empty answers — absence is
  not evidence of absence, and the block is where an answer says how much
  absence it can even speak for. Additive: one object, five fields, eleven read
  tools, pinned by the golden.

- **Per-tenant retention bounds** (#354). `retention_max_age` was one global
  value, so a multi-tenant deployment could not sell differentiated history:
  raising the bound for one tenant charged every tenant's disk for it.
  `tenant_retention_max_age` takes `tenant:duration` pairs (the tenant-token
  precedent); an unlisted tenant keeps the global bound, a listed one is pruned
  to its own bound even when the global is unlimited. A malformed pair refuses
  to boot rather than pruning someone's history to the wrong bound, and a zero
  duration is refused because it would silently mean unlimited. The
  storage-sizing guide now prices tenants individually.

- **The resurrection grace window is tunable** (#353). The 15-minute window
  during which a deleted identity keeps its logical id was a hard-coded
  constant, rediscovered in the field as a suspected defect.
  `resurrection_grace` (yaml / `TOISE_RESURRECTION_GRACE` /
  `--resurrection-grace`) now sizes it: zero or absent keeps the built-in
  default (zero-config posture byte-identical), negative disables the time
  bound and leaves eviction to the cap. Applied uniformly to stacks opened at
  boot and stacks minted later, pinned by tests — two tenants getting different
  resurrection behavior from one config file is exactly the silent divergence
  the knob must not introduce. The ingestion guide no longer claims the window
  is fixed.

- **The OTLP export size cap is configurable, and documented** (#355). The
  4 MiB gRPC receive limit appeared in no documentation while the producer
  contract urged aggressive batching — a 5,000-host inventory sent as one
  export was refused whole. `otlp_max_recv_bytes` raises it deliberately
  (0 keeps the gRPC default), and both the transport table and the
  configuration reference state the cap and its failure mode, so a producer
  learns where batching stops from the docs rather than from
  `ResourceExhausted`.

- **A benchmark gate makes the fast paths contractual** (#355). Every PR
  touching Go runs four guarded benchmarks on merge-base and head on the same
  runner; a statistically significant regression above threshold fails the
  gate. The guarded set is small and named — the durable append and the reads
  the product's promises rest on, including one that degrades by orders of
  magnitude if per-event resolution ever returns to the windowed change read.
  Thresholds are generous on purpose: a gate that cries wolf gets deleted.
  `performance.md` now says what its benchmarks actually measure (the "10k
  hosts" fixture is ~270 real hosts at the fleet's measured 37-entities-per-host
  ratio) and records the fleet-scale numbers.

- **Annotations travel through the shared object store** (#357). The operator
  overlay was node-local: an annotation written on one node of an HA pair was not
  visible on the other. When log shipping is enabled, each maintenance cycle now
  also reconciles every tenant's annotation sidecar with the sink under
  `annotations/<tenant>`, both directions, last-writer-wins by `UpdatedAt` — zero
  new configuration, zero node-to-node coupling: the nodes never talk, they meet at
  the object store, and a single-node deployment simply gains an annotation backup.
  Deletions travel because a removal is now a **write** — a tombstone with a fresh
  timestamp — otherwise a deleted annotation is indistinguishable from one that
  never existed and resurrects from the shared store on the next pull. Rows are
  named by the hex of their key; foreign objects under the prefix are skipped, never
  allowed to wedge the sync.

### Fixed

- **Annotations key on identity, not on a logical id** (#349). Each replica
  mints its own ids, so the same machine carries a different id on each node —
  an overlay keyed that way cannot be shared, and it silently lost its rows
  whenever an entity returned after the resurrection window under a fresh id.
  Annotations now key on the identity fingerprint (ADR 0017), which every node
  computes identically from the identifying attributes alone. Rows written
  under the old scheme migrate on first touch — the lazy move writes before
  deleting, so a crash between the two leaves a duplicate the next read
  resolves, never a lost operator note.

## [0.15.0] - 2026-08-20

**The release that answers.** Watching operator agents work real infrastructure
incidents showed that the graph held the answers, but the guidance for reading them
was not reaching the agents. This release improves the reading, not the recording.
Additive only: no wire-contract break, no data migration.

### Added

- **The MCP server tells every agent what it needs to read an answer correctly**
  (#346). The `instructions` channel — delivered to every client at initialize —
  was empty. Resources must be fetched deliberately and prompts are
  user-invocable, so an autonomous agent received no guidance at all, however
  much of it existed elsewhere. It now carries only what changes an answer: start
  from `describe_schema`; bound an incident window with `graph_diff`; what a
  disappearance does not mean; ids are per-replica and re-minted after the
  resurrection window; an address is two hops away; absence is not evidence of
  absence.

- **Disappearances carry their meaning, not just their code.** Every `delete_source`
  on the change feed is glossed as a sentence in a new `disappearance` field, and
  each gloss states what it is **not**: none of `producer`, `liveness_expiry` or
  `cascade` says an operator removed anything. The denial is the load-bearing half —
  a bare enum sitting next to a field named like a cause is easily read as one, and
  mistaken for an operator action.

- **`recent_changes` accepts `from`/`to`, and a truncated answer confesses.**
  Investigating a past incident meant a longer window, whose limit then kept the
  **newest** changes — so an event two hours back was absent from a five-hour
  answer that claimed to cover it, and the tool read as "nothing happened". A
  bounded past window now works directly (the shape `graph_diff` already had),
  every answer names the window it actually read via `window_from` / `window_to`,
  and when the limit truncates, `covered` states which slice came back, how many
  older changes it hid, and how to reach them. A truncated window that reads as a
  complete one is how a graph holding the answer looks like a graph that has none.

- **`DependsOnLocalEndpoint` in the emit SDK** (`pkg/emit` v0.10.0, #343) builds
  the four-key identity of a host-local `network.endpoint` so producers stop
  hand-rolling it — the place the contract was most likely to be violated.
  Forgetting the fourth key on loopback merges every machine's local endpoint into
  one entity; adding it on an RFC1918 peer forks an identity nothing will ever
  join. The helper classifies the address itself: exactly the four host-local
  ranges (`127.0.0.0/8`, `::1`, `169.254.0.0/16`, `fe80::/10`) gain the observing
  host's id, everything else falls back to the three-key edge. It also applies the
  frozen identity canonicalization — RFC 5952 form for IPv6, zone lowercased
  verbatim, IPv4-mapped literals unmapped — so both spellings of one peer derive
  one identity.

- **GraphQL history stops returning heartbeats by default** — the freeze audit's
  walk of the GraphQL schema found the two surfaces answering the same window
  differently: MCP `entity_history` / `recent_changes` exclude `entity.unchanged`
  heartbeats unless asked, GraphQL returned them all. Both queries now take
  `includeHeartbeats` (default `false`), matching MCP's name and default.

  **Behavior change**: a client that relied on heartbeats appearing in
  `entityHistory` or `recentChanges` must now pass `includeHeartbeats: true`.
  Heartbeats dominate a live window, so counts drop sharply — that is the point.

  Also from the same walk: the user guide claimed `entities` returns newest-first
  when it is oldest-first (ascending ULID) and the schema said so — the guide now
  agrees with the code; and `ChangeEvent.dropped` says it is only meaningful on a
  subscription stream, where before a query-side reader could reasonably wait for
  a gap signal that never comes.

- **The HA docs state what replicas agree on — and what they legitimately do not**
  (#338). Replicas converge on stable topology; they do not necessarily agree, at
  an instant, on connection-derived `depends_on` edges, which are removed by
  absence per source and can flicker between producer cycles. Diagnosed twice as a
  suspected defect before being written down. The section also names the two
  comparison traps: ids are minted per instance (diff identities, never ids), and
  connection edges must be compared over a window, never at an instant.

- **The debug UI names its tenant on every page, and offers a switcher** (#335).
  Diagnosed as a live incident once: a producer's entities were in another tenant,
  the obvious page read empty, and the conclusion was "the producer stopped". An
  empty view that does not say what it is empty *for* is indistinguishable from
  nothing having been emitted. The header now carries the tenant id, and — when
  tenant selection is client-controlled — a zero-JS dropdown listing the tenants
  on disk, driven by a new `?tenant=` query parameter (a plain HTML form cannot
  set a header).

  Under claim-derived tenancy (derive-only / OIDC) the switcher and the query
  parameter are both absent, deliberately: the tenant comes from the verified
  claim, and a scoped reader must not learn which other tenants exist (ADR 0028).
  The tenant is still named — only the enumeration is withheld.

  The footer's stale "phase 1 · no authentication" line, written before auth
  existed, is replaced by the accurate "development aid — off under --production".

### Changed

- **The 1.0 freeze audit walked the whole MCP surface.** The twelve tools hold up:
  `entity_id`, `as_of`, `max_depth`, `limit`, `verbosity`, `truncated` and `total`
  are spelled identically across every tool that has them, and each tool that can
  truncate says so. Two nested `count` fields on `describe_type` were the only
  bare ones left and now carry descriptions like their siblings.

- **Two conventions are stated once in the stability policy** rather than repeated
  per field, and both are frozen at 1.0 because changing either breaks clients:
  absence is an **empty string, not null** for scalars (optional *objects* stay
  nullable), and **`count` is scoped to the object carrying it** while `total` is
  the population before the limit.

- **The MCP golden pins shape, not prose.** Field descriptions are deliberately
  outside it, so the wording an assistant reads stays improvable after 1.0;
  renaming or retyping a field does not.

- **The MCP guide drops its claim that one call usually suffices**, and gains the
  traps that have each made a competent consumer draw a wrong conclusion from a
  correct query. Stopping at the first call is exactly the mistake the old wording
  encouraged: the address of a host is a `network.address` entity two hops away,
  not an attribute on it.

- **The ingestion guide states the 15-minute resurrection window** (#344). Return
  inside it and an entity keeps its logical id and one continuous history; return
  after it and the same identity is minted a fresh id whose history does not reach
  back. The behavior has shipped since 0.7.0 and was documented nowhere a consumer
  would look, so it was rediscovered in the field as a suspected defect — along
  with its two consequences, now written down: never persist a logical id between
  investigations (keep the identity and re-resolve), and ids are per-replica.

## [0.14.0] - 2026-08-17

**Reachability, and the first deprecation.** A fourteenth entity type makes *why
can't A reach B* a graph question, and the 1.0 freeze audit opens by naming what
will not survive it. No wire-contract break, no data migration; everything
additive except the log-format note below.

### Added

- **`entity.delete.reason` gets a recommended core, and is stated as a distinct axis
  from `delete_source`.** The two answer different questions — `delete_source` is
  *who authored the disappearance* (Toise writes it, ADR 0033), the reason is *why
  the producer decided* (the producer writes it, stored verbatim) — so producer
  values are **not** a subset of the source's. Aligning them would restate a fact
  the consumer already owns, and drift the moment Toise gains a fourth source.

  The enum stays open. What is new is a recommended set so producers converge
  without being policed: `terminated`, `evicted`, `scaled_down`, `user_requested`,
  `expired`, `parent_removed`, and **`unmonitored`**.

  `unmonitored` is the one that earns the section. The other six say the *resource*
  ended; `unmonitored` says the *observation* did and the resource may still be
  running. A database entity that vanishes because someone edited a probe list must
  not read as "the database is gone" — that is the reading that causes an incident.
  It is the producer-side mirror of `liveness_expiry`: there Toise says *I stopped
  hearing*, here the producer says *I stopped looking*.

- **`pkg/emit/wire` being stdlib-only is now enforced by a test**, not just promised
  in a doc comment. The reference producer adopted the contract precisely because it
  could take the vocabulary without the transport — its agent already owns one OTLP
  rail carrying the tenant header and relay enrichment, and a second OTLP client
  would have reintroduced the drift a shared contract exists to remove. One
  convenience import would have closed that door silently. Verified alongside: a
  module importing only `wire` requires `pkg/emit` and nothing else after
  `go mod tidy` — module-graph pruning keeps grpc and pdata out.

### Deprecated

- **The three legacy relation types — `routes_via`, `forwards_to`, `adjacent_to`
  — are deprecated and will be removed in 1.0.** All were superseded under
  topology-as-entities (ADR 0022) and have been documented as "do not emit" since:
  use `network.route` + `has_route` + `next_hop_via`, `connected_to` to the learned
  port, and port-to-port `connected_to` respectively.

  They remain **accepted** at the boundary and still appear in
  `wire.RelationTypes()`, because that list states what the boundary accepts rather
  than what a producer should emit. The constants now carry a Go `Deprecated:`
  marker, so an IDE or linter flags any remaining use.

  This notice is what makes the removal possible: the stability policy requires a
  deprecation in a release preceding the removal, and 1.0 is where the surfaces
  freeze.

### Added

- **`network.segment` entity type, with `attached_to` and `has_segment`** (ADR 0034).
  A segment is a broadcast and reachability domain bearing an assigned identifier —
  the thing that makes *why can't A reach B* a graph question. It was previously
  nothing: none of the network types names it, so producers carried overlays as
  metric labels, queryable but not traversable.

  ```
  service.instance --has_segment--> network.segment   (the cluster declares it)
  container        --attached_to--> network.segment   (the workload joins it)
  ```

  **Only `swarm:<network-id>` is a frozen identity subtype.** `k8s:` and `vlan:` are
  deliberately left open, and that is the decision rather than an omission:
  Kubernetes has no object to identify in the default flat-network case, and a VLAN
  id is not globally unique while a VLAN trunked across five switches is one segment
  rather than five. An identity engraved wrongly costs a migration; an open one
  costs a sentence.

  **Membership is necessary and not sufficient for reachability.** Network policies
  restrict on top of it, and on a flat cluster network shared membership says almost
  nothing. Likewise the impact direction states a dependency without promising an
  event: no producer can mark a segment down, so `impact_of` answers a hypothetical
  while nothing propagates at runtime. Do not alert on segment-failure propagation.
  The alertable event is on the edge — a container losing its attachment.

  Ships for producers as `wire.TypeNetworkSegment`, `wire.RelTypeAttachedTo` and
  `wire.RelTypeHasSegment` in **`pkg/emit/v0.9.0`**; the engine registry derives
  from those constants. As always the two are not interchangeable: the SDK tag lets
  a producer compile, this release lets it emit.

## [0.13.0] - 2026-08-13

**One answer per question — the identity release.** Three places where the same
question had two answers, or none: a `same_as` group answered differently on MCP
and GraphQL, a `host.id` spelled two ways by two producers, and a `db` fallback
identity the contract never specified. No wire-contract break, no data migration.

### Added

- **The conformance kit fails on a mis-rendered `host.id`.** `/etc/machine-id` holds
  32 hex digits with no separator; a library that formats the same bytes yields a
  hyphenated UUID. Same machine, two strings, and under exact identity that is two
  entities with nothing in the graph saying they are one. The kit now rejects the
  raw 32-hex form and a hyphenated UUID carrying uppercase hex, **wherever `host.id`
  appears** — a `host` identity, a `compute.vm`'s hypervisor id, a host-local
  `network.endpoint`'s fourth key, a relationship target.

  A failure rather than an advisory, because the defect is silent and surfaces
  months later against an entity everything already points at. **If your producer
  already emits another rendering in production, coordinate the change rather than
  switching on upgrade** — your graph is keyed on that form, and aligning re-keys
  every host. The check's message says so.

  Consumed via `pkg/emit/conformance`, so it reaches producers with the next SDK tag.

- **The `db.instance.id` fallback is written into the contract** as
  `<db.system.name>:<port>@<host.id>`, reusing the `@<host.id>` shape already
  defined for `service.instance`. The tier was missing — the contract stopped at
  "an operator-configured logical instance name" — and MariaDB and Redis expose no
  stable identifier, so a producer reasonably invented `address:port`. That value is
  byte-identical on every machine, collapsing every local database into one entity
  whose attributes flip between servers.

  A consequence for operators: local databases were held back by the
  host-local-literal anti-collapse rule and had no `runs_on` at all. With a unique
  identity they gain one, so a local database enters its host's impact radius for
  the first time.

  The contract also documents **how to migrate an identity** — an unconditional
  explicit delete of the old one, and a one-cycle `same_as` bridging the two — and
  the trap that follows: the cascade removes the bridge with the deleted entity, so
  a current-state query for `same_as` reads **zero** after the cutover and looks
  like a failure to emit. Verify with a dated read at the cutover instant.

- **GraphQL `recentChanges` takes an optional `window`, defaulting to `1h`** —
  matching the MCP `recent_changes` tool, where it was already optional with that
  default. The same question asked over either surface now takes the same shape.
  Backward compatible: an explicit window still works, and an unparseable one is
  still rejected.
- **`ENTITY_IDENTITY_CHANGED` is documented as never emitted**, in the schema and
  the GraphQL guide. Under exact identity matching an identity change is a
  different entity, so nothing produces it — but the value is retained to replay
  logs written before that rule and cannot be removed. It was listed in the change
  taxonomy with no hint of this, so a consumer could reasonably have written a
  handler for an event that will never arrive.
- **The stability policy states what parity between MCP and GraphQL means**: the
  surfaces are deliberately not feature-equal (GraphQL is the typed query surface,
  MCP adds traversal and interpretation), but where both answer the same question
  they answer it identically — same walk, same thresholds, same defaults. A new MCP
  tool does not oblige a matching GraphQL query.
- **GraphQL `canonical(id, asOf)` query** — the ADR 0020 identity overlay, until now
  reachable only over MCP. It returns the entities that high-confidence `same_as`
  edges assert are the same real thing as the one queried, transitively, plus the
  links justifying it; null when nothing qualifies. Gated by the same configured
  `identity_confidence_threshold` as MCP.

  A GraphQL consumer previously had to walk `same_as` itself and pick its own
  threshold, which is how two read surfaces come to disagree about whether two
  entities are one machine. The walk now lives in one place (`internal/canonical`)
  and both surfaces call it, so they cannot drift.

  It is a top-level query rather than a field on `Entity` so `asOf` selects the
  graph the belief is read from: a group is derived from edges, and edges change
  over time like anything else.

### Fixed

- **The liveness sweep counts entities and relations apart** (#309). It logged
  `liveness sweep expired stale entities count=14` for a pass that expired 7
  entities and cascaded 7 relations: the label said entities, the number was both.
  During a flap triage that ratio is the signal — a pass that expired one entity
  and cascaded twenty edges reads nothing like one that expired twenty entities.

  **Log format change**, worth knowing if you parse these lines: the message is
  now `liveness sweep expired stale records` with `entities=` and `relations=`
  instead of a single `count=`.

## [0.12.0] - 2026-08-11

**The pod.** A thirteenth entity type, and the first vocabulary addition since the
type set became something producers import rather than retype. Additive: nothing
about existing types, relations or events changes.

### Added

- **`pod` entity type** — a Kubernetes pod, the unit of scheduling and of failure,
  identified by the **UID Kubernetes assigns** and never by `namespace/name`, which
  is mutable and reused. Relations compose from the existing vocabulary:
  `container` runs_on `pod` runs_on `host`. No new relation type — `runs_on`'s
  From/To pairing is advisory and its impact flows target to source, so a node
  failing takes its pods, which take their containers, transitively.

  A pod is not a container and modelling it as one would collide or triple-count.
  Leaving it out and keeping the pod name as a container attribute was the other
  option considered, and it fails for a reason met before in this project: an
  attribute you have to string-match on is not a join. The argument that settles it
  is telemetry — the network namespace is shared per pod, so pod-scoped network
  measurements describe the pod and nothing else, and a type that owns telemetry
  needs an entity to attach it to.

  Ships for producers as `wire.TypePod` in **`pkg/emit/v0.7.0`**; the engine
  registry derives from that constant. Both versions are needed and are not
  interchangeable: the SDK tag lets a producer compile, this release lets it emit,
  since the boundary refuses unknown types under the default strict vocabulary.

## [0.11.0] - 2026-08-11

**Vocabulary and correlation — the contract-hygiene release.** Fixes a read-surface
answer that was quietly wrong, and gives producers the type vocabulary they were
previously obliged to retype by hand. No wire-contract break, no data migration.

### Added

- **The entity and relation type vocabulary is exported from `pkg/emit/wire`**
  (#313): twelve entity types and thirteen relation types, legacy ones included,
  plus `EntityTypes()` / `RelationTypes()`. A producer no longer spells types by
  hand — the vocabulary lived in `internal/model`, which is not importable, so
  every producer kept private constants and one product could spell the same type
  two ways with nothing failing. Naming follows the constants already published
  (`TypeHost`, `RelTypeRunsOn`); `RelTypeSameAs`, `RelTypeDependsOn` and
  `TypeNetworkEndpoint` keep their names and values.
- **Who owns what** is recorded in the API stability policy (#314): Toise holds
  the vocabulary and the wire form, a producer holds the transport and the
  verification of its own emission — each side owns what it can verify.

### Changed

- **`Entity.RichAttributes` is presented first**, as the normal path for
  descriptive attributes: a capacity, a frequency or a flag is a number or a
  boolean and stays one on the wire. `Attributes` follows as the shortcut for
  values that genuinely are strings. Declaring the string map first and calling
  the typed one "the rarer structured case" led a producer to conclude the SDK
  could not carry typed values at all. No wire change — both maps always landed
  in the same place.

### Fixed

- **`telemetry_keys` inherits join keys only from the entity that owns the one
  asked about** (#312). It previously walked one hop over *every* relation, so an
  entity with no key of its own reported the identity of whatever happened to
  touch it: a `db` seen only through `monitors` returned the monitoring agent's
  `service.name`, and a consumer trusting the answer queried the wrong machine's
  telemetry. Inheritance is now restricted to ownership hops and is directional;
  `monitors`, `depends_on`, `connected_to` and `next_hop_via` contribute nothing.
  Graph traversal is unchanged — only key derivation was at fault.
- `db.instance.id` joins the telemetry join-key set, noting with
  `network.device.id` that a remote target's identity rides each datapoint rather
  than the producer's resource.
- `telemetry_keys` guidance now states where the round trip holds — guaranteed on
  the OTLP rail, dependent on the collector's resource-to-label conversion on a
  Prometheus-family backend, absent from a producer's own scrape endpoint — and
  an empty result reads as "no key exists" rather than "none found yet".

## [0.10.0] - 2026-07-30

**Delete provenance and host-scoped endpoints — the producer-alignment release.**
Ratifies the 2026-07 alignment round with the reference producer (senhub-agent
#454/#698/#239/#222): the change feed now says **who authored every
disappearance**, and loopback/link-local endpoints stop collapsing across hosts.
Every change is additive and backward compatible: no wire-contract break, no data
migration; newly written events carry schema version `1.1`, older events read back
unchanged. Field-validated end to end on a live instance before merge (all three
provenance values, non-retroactivity, resurrection continuity, cross-host
resolution isolation).

### Added

- **`delete_source` — consumer-authored provenance on disappearance events**
  (ADR 0033). An expired entity and a reason-less producer delete were
  indistinguishable, and `relation.removed` covered three origins with no
  discriminant — exactly the triage question a flapping incident asks ("did my
  agent delete this, or did Toise reap it?"). Every `entity.deleted` /
  `relation.removed` now carries its author: `producer` (explicit delete or
  removal-by-absence), `liveness_expiry` (no heartbeat within
  `entity.report.interval`), or `cascade` (an endpoint died and took the edge).
  Exposed as `delete_source` on MCP `recent_changes` / `entity_history` /
  `graph_diff` (including the `entities_transient` flap bucket) and as
  `deleteSource` on GraphQL `ChangeEvent`. `delete_reason` stays producer-supplied
  verbatim in both directions — Toise never writes it, and never derives from it.
  Events recorded before 0.10.0 read back with an **unknown** source, never
  re-labeled `producer`.
- **Host-scoped loopback/link-local endpoints** (ADR 0032 addendum). A
  `network.endpoint` whose address scope is narrower than the observation domain —
  exactly `127.0.0.0/8`, `::1`, `169.254.0.0/16`, `fe80::/10` — now carries the
  observing host's id as a **fourth identity key** (`host.id`), so every host's
  `127.0.0.1:5432` is its own node instead of one silently merged lie. Routable
  ranges (including RFC1918 and CGNAT) keep the 3-key form and their cross-observer
  join. The MCP read-time resolution honors the scope: a scoped endpoint resolves
  only against its own host's listeners (or the host), never through the
  fleet-wide bind scan. The conformance fixture pins the 4-key form, and the
  contract freezes address canonicalization (explicit-prefix zeroed-host CIDR,
  RFC 5952 for IPv6 identity values).
- **`telemetry.relay.*` relayed-span provenance keys** (contract). The
  vendor-neutral spelling for "this telemetry passed through this agent on this
  host": `telemetry.relay.host.id` / `.host.name` / `.instance.id`, first-relay-wins
  with atomic set insertion, provisional pending upstream semconv#759.
- **Producer sizing rule made explicit** (contract): the recommended ×3 slack on
  `entity.report.interval` applies to the **effective re-emission cadence** (what
  the consumer can observe, e.g. the unchanged-state suppression cadence), not the
  internal heartbeat tick — the base error behind the senhub-agent #454 mechanical
  flap.

### Changed

- Toise event schema version `1.0` → `1.1` (additive: the protobuf gains the
  `delete_source` field; pre-1.1 logs and snapshots replay unchanged).

### Security

- **grpc v1.82.1** (GO-2026-6061) and **Go toolchain 1.26.5** (GO-2026-5856,
  `crypto/tls`), in both the server and the `pkg/emit` module. `govulncheck` is
  symbol-clean again on both. The SDK-side bump reaches producers with
  `pkg/emit/v0.5.1`.

## [0.9.2] - 2026-07-03

**Graph viewer overhaul (example only).** This release changes only the
`examples/graph-viz` consumer — a standalone, dependency-free page that reads the
GraphQL API. The server and the `pkg/emit` SDK are unchanged, so the binaries are
functionally identical to 0.9.1; no wire-contract change, no data migration.

### Added

- **Time-travel timeline.** A graduated ruler with absolute time labels on nice
  boundaries and a cursor whose exact timestamp follows the drag; view the topology
  as-of any past instant via the `entities(asOf:)` / `relations(asOf:)` arguments, plus
  a **replay / fast-forward** mode to scrub through history like a video.
- **Change-density heatmap** behind the timeline: one row per entity type, a
  contribution-graph grid whose cell colour and intensity show how many changes that
  type saw in each slice of the span, so busy periods stand out at a glance. **Drag
  across it to zoom** the timeline into a period.
- **Display options**: a static-layout toggle (fixed positions, no re-animation on
  updates), an edges **on / labels / off** toggle to declutter, and a **search filter**
  that hides everything whose identity/attributes don't contain the query (to isolate,
  e.g., an application).
- A **resizable detail panel** for a clicked entity, with a close button.

### Changed

- The layout now **settles into legible star/hub clusters** and freezes there — computed
  with the canvas hidden and revealed already laid out, instead of a drifting hairball
  that flies in. Edges are faint and label-free by default so large graphs stay readable.

### Fixed

- Long identity/attribute values no longer overflow and clip in the detail panel; the
  density profile counts real changes (heartbeats excluded), not the heartbeat flood.

## [0.9.1] - 2026-07-03

**Correctness and hardening from a full engineering review.** A patch release that
closes a silent time-travel data bug, an audit-attribution bug, and a cluster of
durability, tenant-lifecycle, and security residuals, and completes the `same_as`
identity-belief path end to end. Every change is additive and backward compatible:
existing producers, consumers, and deployments keep working unchanged; no wire-contract
break, no data migration. The producer SDK moves to `pkg/emit/v0.4.0`.

### Added

- **`same_as` confidence and basis, end to end** (SDK `pkg/emit/v0.4.0`). A producer
  can now assert an identity belief — "these two nodes are the same real thing,
  confidence 0.95, basis `ifPhysAddress`" — via `Relationship.Confidence`/`.Basis` on
  the SDK and `confidence`/`basis` on the `same_as` descriptor at ingest. The read-time
  canonical overlay (ADR 0020) collapses those beliefs; until now it had no way to be
  fed and was inert. Belief attributes ride only on `same_as` edges; other embedded
  edges stay attribute-free. The conformance kit advises on a `same_as` edge whose
  confidence is missing or out of `[0,1]`.

### Fixed

- **As-of queries silently dropped live entities past the retention horizon.** After
  pruning, an as-of fold for an instant between the retention horizon and now could omit
  a still-live entity whose only surviving event was a recent heartbeat — returning a
  graph missing real infrastructure, with no error, to LLM and GraphQL callers alike.
  Retention now re-materializes a baseline event at the horizon for such entities
  (self-cleaning, no unbounded growth). ADR 0013 amended.
- **Operator writes were audited under the wrong tenant.** Every `annotate_entity` was
  recorded as tenant `default` (and a derive-only scoped token's write was misattributed)
  because the resolved tenant was never stamped into the request context. Fixed at the
  tenant router, so the audit trail attributes every write to the tenant it targeted.
- **A gapped or overlapping shipped log was replayed silently.** Log restore now
  validates segment contiguity and hard-errors on a gap or overlap instead of rebuilding
  a wrong graph; a marshal error on ship is surfaced, and the cursor cache is invalidated
  on a failed put.
- **Tenant lifecycle.** `MaxTenants` is enforced atomically under concurrent first-use
  (no over-mint past the cap), and `delete-tenant` refuses to run against a live server
  (it takes the pebble lock) instead of removing an open store's files.
- **A mass expiry no longer stalls ingestion.** When a producer dies and its whole
  subtree lapses at once, the sweep commits every expiry in one durable batch (one
  fsync) instead of one per entity and edge.
- **The conformance kit rejected the AnyValue `entity.description` Toise itself emits**
  since 0.9.0, and a producer-guide snippet told producers to retry a permanent
  `PartialError`. Both corrected.

### Security

- **OIDC/JWT role claim.** A configured-but-absent, empty, or unrecognized role claim is
  now a hard reject instead of a silent grant of the full role.
- **`ingest_mtls_only`.** A configuration that would leave the read surface open (no read
  authenticator, or `derive-only` tenancy a client certificate cannot carry) is refused
  at startup rather than silently serving reads unauthenticated.

## [0.9.0] - 2026-07-01

**Strict OpenTelemetry entity-events (1.58.0) alignment and read-surface security.**
0.9.0 promotes the 0.9.0-beta line to stable and adds an out-of-order relation fix and
a Go toolchain security bump. Every change is additive and backward compatible: existing
producers, consumers, and deployments keep working unchanged, and the zero-config single
binary is untouched. No wire-contract break, no data migration.

### Added

- **Full AnyValue fidelity for `entity.description`** (#259). Descriptions carrying
  arrays and nested maps are ingested faithfully end to end (ingest → store →
  projection → GraphQL/MCP) instead of dropping the non-scalar parts; composite values
  render as compact JSON tagged `array` / `kvlist`. Identity stays scalar by contract
  (ADR 0018). ADR 0004 amended.
- **`entity.delete.reason`** (#260). A producer's motive on a delete (open enum —
  `terminated`, `expired`, `evicted`, … — never validated against a closed set) is
  captured, persisted, and exposed on MCP `recent_changes` / `graph_diff` and GraphQL
  `ChangeEvent.deleteReason`.
- **Decoupled ingest and read authentication** (#262). New opt-in `ingest_mtls_only`
  (`TOISE_INGEST_MTLS_ONLY`, requires `tls_client_ca_file`): OTLP ingest is
  authenticated by mutual TLS alone — no bearer — while GraphQL/MCP keep requiring their
  per-client scoped tokens (role read / full, individually revocable) or OIDC. Default
  off; the bearer-on-ingest posture is unchanged. ADR 0028 amended.
- **Producer SDK `pkg/emit` v0.3.0.** `Entity.RichAttributes` (`map[string]any`) emits
  the full AnyValue (arrays, nested maps); `Entity.DeleteReason` emits
  `entity.delete.reason`. Additive: scalar-only producers are byte-for-byte unchanged
  and the published conformance fixture still holds.

### Changed

- **`entity.report.interval == 0` (or absent) = no cadence** (#261), locked by a
  conformance test: such an entity is only ever removed by an explicit `entity.delete`,
  never expired by the liveness sweep.
- **ADR 0031 ratified** — 1.0 stability is decoupled from the upstream entity-events
  spec status (#257); the pre-1.0 versioning message aligned with the pinned contracts
  (#258).

### Fixed

- **Relation buffer no longer drops a parked edge whose target reappears periodically**
  (#269). An out-of-order edge (e.g. `runs_on -> host` where the host heartbeats on a
  slower cadence than the buffer TTL) is now held for at least one source re-emit cycle,
  so the endpoint's next heartbeat attaches it instead of the sweep dropping it. The
  hold auto-scales from the source's `entity.report.interval`; edges without a reported
  interval keep the previous behaviour.

### Security

- **Go toolchain bumped to 1.26.4** (#271), resolving three reachable standard-library
  advisories flagged by `govulncheck`: GO-2026-5038 (quadratic `mime.WordDecoder`,
  reachable via the S3 log sink), GO-2026-5037 (inefficient `crypto/x509` hostname
  parsing, reachable via the S3 sink and ingest), and one further stdlib advisory. No
  application code changed.

## [0.8.0] - 2026-06-22

**The SaaS-readiness release.** 0.8.0 lands the two pillars a multi-tenant,
externally-exposed Toise needs — **access security** and **resilience/HA** — plus
a **multi-source identity** overlay and a major **attribute-enrichment** pass.
Everything is **additive and opt-in**: the zero-config single-binary path is
unchanged (and now guarded by a CI smoke test). **Not a wire-contract break, no
data migration** — see the
[0.7 → 0.8 migration guide](docs/migration/0.7-to-0.8.md).

### Added

- **Resilience & HA (ADR 0029).** Scheduled online backups (`backup_dir`);
  continuous event-log shipping to a directory or an **S3-compatible store**
  (`log_shipping_*` — AWS S3 / MinIO / Ceph / R2); `restore-log` to rebuild a data
  dir from shipped segments (a directory or S3); read HA via N stateless replicas;
  per-tenant scaling by a per-node cap (`max_tenants`) plus horizontal sharding,
  with a `toise_tenants_open` gauge.
- **Multi-source identity (ADR 0020).** Producer-asserted `same_as` belief edges
  (confidence + basis); a read-time **canonical view** on `get_entity` above a
  configurable confidence threshold; alias-aware `impact_of` and `find_path`.
- **Attribute enrichment.** A cross-cutting governance vocabulary (ownership,
  criticality, location, lifecycle) advertised on `describe_schema`; attribute
  filtering on the GraphQL `entities` query (parity with `find_entities`); pinned
  descriptive vocabularies for `host` / `network.device` / `network.interface` /
  `compute.vm` / `service.listener` and the remote-probe entities (AT8–AT13).
- **Deployment & operability.** ADRs 0028 / 0029 / 0030 ratified; a consolidated
  "Deployment tiers & SaaS operations" guide; a tier-0 zero-config CI smoke test.

### Security

- **Access security for multi-tenant SaaS (ADR 0028).** `derive-only` tenant trust
  mode (anti-spoofing — the tenant is derived from the token, the client header is
  ignored); bearer tokens **hashed at rest** (SHA-256); **per-tenant RBAC**
  (role-scoped tenant tokens); **OIDC/JWT** verification on the read surfaces;
  optional **mTLS** (client-cert auth) on OTLP ingest; an append-only **audit log**
  for operator writes. All off by default; absence never degrades the zero-config
  path (ADR 0030).

### Changed

- The network-interface state key is canonicalized on `oper_state` (the engine's
  recognized spelling); `listens_on` is documented as a **bare edge** — the port
  lives on the `service.listener` entity.
- `restore-log --from` is now optional: with no `--from` it restores from the
  configured shipping target (S3 or `log_shipping_dir`).

### Fixed

- `go install …/cmd/toise-server@latest` works again (require the published
  `pkg/emit` tag instead of a local `replace`).
- The `/viz` graph no longer truncates at the 200-item page cap.
- The cold subcommands (`checkpoint`, `restore-log`, …) no longer error when
  shipping environment variables are present.
- A wall-clock-racy registry boot-grace test now uses an injectable clock.

## [0.7.0] - 2026-06-15

**The integration release.** 0.7.0 widens what an integrator can do with Toise:
an AI assistant gets pinnable context and ready-made workflows, operators can
annotate the graph, a dashboard can hold a token that can never write, and a
producer in any language can prove it is on-spec before it ships. It also lands
the identity hardening (resurrection, connection topology) and the audit P1/P2
lot. **Not a wire-contract break**, no data migration; one MCP argument was
renamed — see the
[0.6 → 0.7 migration guide](docs/migration/0.6-to-0.7.md).

### Added

- **Operator annotations** — `annotate_entity` (MCP) and the **first GraphQL
  mutation** `annotateEntity` attach free-form key/value notes (owner, runbook,
  ticket) to an entity as an **overlay**: kept in a per-tenant sidecar, surfaced
  on `get_entity` and `Entity.annotations`, never mixed into producer truth or
  the event log, never replayed. Merge semantics; an empty value removes a key.
- **MCP resources and prompts.** Resources expose pinnable context under
  `toise://` — `toise://schema` (the live graph schema as JSON), `toise://guide`
  (a markdown orientation), and the template `toise://entity/{id}`. Prompts ship
  ready-made operator workflows: `investigate_incident`, `blast_radius`,
  `explain_entity`, `whats_changed`.
- **Token roles.** Bearer tokens can be **read-only** (`TOISE_READ_TOKENS`, the
  query surfaces only — a dashboard or assistant that must never write) or
  **ingest-only** (`TOISE_INGEST_TOKENS`, OTLP only — a producer that must never
  read), alongside full tokens (`TOISE_AUTH_TOKENS`, both). A read-only token is
  refused on `annotate_entity`.
- **Verbosity tiers.** `find_entities`, `get_entity` and `get_neighbors` take an
  optional `verbosity`: `compact` returns just id/type/label (cheap to scan a
  large set), `full` (default) adds identity and attributes.
- **`toise-conformance` CLI** — validate a producer's OTLP entity-event output
  against the wire contract **without a running Toise**, in any language: pipe
  it the `ExportLogsServiceRequest` bytes (protobuf or JSON). Exit 0 conformant,
  1 on rejections (`-strict` also fails on advisories). Plus a **producer
  directory** documenting the SDK, the example producers, and external ones.
- **API stability policy** (`docs/api-stability`) and a golden contract test
  that pins the entire MCP surface — tools (name + input/output fields),
  resources, and prompts — so any change is deliberate and fails the build until
  the golden is regenerated.
- **Identity-stable resurrection.** An entity re-asserted within a bounded grace
  window after deletion keeps its logical id instead of forking a new one.
- **Connection-topology endpoints** with read-time peer resolution.
- **New entity types** `compute.vm` and `container` in the built-in registry.
- **`get_neighbors` digest** (`total`/`truncated`) and unified traversal-depth
  naming across `get_neighbors`/`find_path`/`impact_of` (`max_depth`).
- **`toise-server delete-tenant` and `drop-snapshot`** subcommands; a
  `prune_horizon` metric; per-tool MCP query observability via a shared Observer
  seam.
- **Producer examples** (`examples/producer-{minimal,docker,uptime,systemd}`), a
  "Write a producer" guide, and contributor on-ramps.

### Changed

- **MCP `get_neighbors` renamed `depth` → `max_depth`**, matching `find_path`
  and `impact_of`. Breaking for clients that passed `depth`.
- **One streaming as-of fold** now backs both MCP and GraphQL time-travel reads
  (shared, horizon-checked, concurrency-bounded), replacing duplicated
  materialize-then-fold paths.
- **Graph traversal goes through the adjacency index** instead of scanning all
  relations; the embedded-relation buffer is indexed by waited-on endpoint hash.

### Fixed

- **`Sweep` returns its commit errors** so the liveness-sweep error metric is
  actually reachable.
- **A tenant whose store fails to open is quarantined at boot** instead of
  taking down the whole server.
- **Live entities are counted by membership** (phantom-delete: a deleted entity
  no longer skews the count).
- **The SDK validates `eventName` and rejects a sub-second `Interval`** before
  it reaches the wire.
- GraphQL `entities` ordering documented correctly; the `ChangeType` mapping is
  pinned. Tenant and log-level config validation tightened; store meta recovery
  hardened; the `:latest` image tag is gated on stable release tags.

## [0.6.0] - 2026-06-12

**The corrective release.** A second full audit ran against 0.5.0 the day it
shipped; this release closes its entire P0 lot in one pass — the SDK now
*tells you* when records are rejected, the conformance kit promises exactly
what it checks, backups can no longer back up nothing, reads no longer trip
over maintenance, the liveness memento protects default deployments, and the
project moves to standard Go versioning (v-prefixed tags, independently
versioned SDK module). No wire-contract change, no data migration; the
sharper behaviors are listed in the
[0.5 -> 0.6 migration guide](docs/migration/0.5-to-0.6.md).

### Changed

- **MCP `get_entity` argument renamed `id` -> `entity_id`**, aligning it with
  every other entity-taking tool (`get_neighbors`, `entity_history`,
  `telemetry_keys`, `impact_of`); the 0.5.0 recette flagged the odd one out.
  Breaking for MCP clients that called `get_entity` with `id`.
- MCP `recent_changes` no longer requires `window`: omitted, it defaults to
  the last hour.
- **The `toise-emit` SDK is its own Go module with independent versioning**
  (#160, ADR 0027). `github.com/toise-dev/toise/pkg/emit` now pulls only the
  OTel pdata types and gRPC into a producer's module graph — none of the
  server's storage or query stack — and is released on its own cadence with
  `pkg/emit/vX.Y.Z` tags (first: `pkg/emit/v0.1.0`), at which point
  `go get github.com/toise-dev/toise/pkg/emit@v0.1.0` resolves. The import
  path is unchanged.
- **Server release tags are v-prefixed from `v0.6.0`** (#160, ADR 0027): the
  old no-`v` convention made every release uninstallable as a Go module
  version. `0.1.0`–`0.5.0` are not retro-tagged (a tag push would re-trigger
  the release workflow and duplicate releases). Release assets and the GHCR
  image carry the v-prefixed tag verbatim; docs URLs keep the unprefixed
  `/docs/0.6.0` style.
- **The conformance kit's claim is rescoped and sharpened** (#159): passing
  `Check` means never rejected per record **for shape reasons** — type-registry
  membership is a separately enforced layer unless `accept_unknown_types` is
  set. `Check` now also flags empty attribute keys (a rejection in every mode)
  and returns a new *advisory* problem (`Problem.Advisory`) when a
  ResourceLogs carrying entity events has no usable `service.instance.id`
  (ADR 0019). Producer CI that fails on any returned problem will now fail on
  a missing instance id: set a stable one, or skip `Advisory` problems.
- **Snapshots are on by default** (`snapshot_interval: 5m`) and a final
  snapshot is written per tenant at graceful shutdown, so the liveness memento
  (#139/#150) actually protects default deployments. Restored liveness
  deadlines are floored to `now + interval`, preventing a spurious
  delete-storm-and-recreate after downtime longer than producers' heartbeat
  intervals; a truncated liveness section in a snapshot degrades to a warning
  instead of failing the tenant's boot. (#164)
- **`toise-server checkpoint` is strictly read-only** (#162): it refuses a
  missing data dir, an unmigrated legacy single-tenant layout, and a dir with
  no tenant stores — previously it minted a fresh empty store, "backed it up",
  and exited 0 — and it no longer mutates a valid source (no format-version
  stamp, no default tenant minted alongside real ones). It now resolves its
  data dir with the server's exact config precedence and gains
  `--config`/`TOISE_CONFIG` support.

### Added

- **`pkg/emit/wire` — the single in-repo spelling of the entity-events wire
  vocabulary** (#160): event names, attribute keys, relationship-descriptor
  keys, and the producer-identity resource attribute, stdlib-only, imported by
  the SDK, the conformance kit, and Toise's own ingest. The frozen fixture
  still pins the contract against the world; the shared constants pin the
  repo's two sides against each other, and the two previously untied
  constants (`entity.report.interval`, `service.instance.id`) gain end-to-end
  behavioral tests.

### Fixed

- **History reads no longer fail during maintenance** (#161): `entity_history`,
  `recent_changes`, `graph_diff`, every as-of fold, and their GraphQL
  equivalents could error with `pebble: not found` when a query overlapped
  heartbeat coalescing or retention pruning; dangling secondary-index entries
  (which deterministically mean coalesced/pruned history) are now skipped.
- **Pre-1970 event-time inputs are rejected at the parse boundary** (#165):
  the time index encodes unsigned nanoseconds, so an `as_of` of 1950 returned
  the entire current graph dressed up as ancient history and a pre-1970
  `graph_diff` `from` yielded a silently empty diff; both now return a clean
  error on MCP and GraphQL alike.
- **An unknown embedded `relationship.type` is rejected per record** (#163)
  via OTLP partial success, like every other contract violation, instead of
  failing the whole batch as retryable and poisoning the producer's export
  loop while its valid sibling records never persisted.
- **The SDK surfaces OTLP partial success** (#158): when Toise accepts an
  export but rejects records as contract violations, `State`/`Delete` now
  return a typed `emit.PartialError` (rejected count + the server's first
  rejection reason, detectable with `errors.As`) instead of a silent `nil`.

## [0.5.0] - 2026-06-11

**The time-travel and producer-SDK release.** 0.5.0 completes the audit-driven
P2 lane: the bi-temporal log becomes queryable in the past tense (`as_of` on
every read surface), failures become predictable (`impact_of` blast radius),
producers get a real SDK with a byte-pinned published contract, and the
remaining unbounded internals (tombstones, vocabulary coupling, subscription
backpressure, restart liveness) are closed. No wire-contract change, no data
migration; a handful of sharper behaviors are listed in the
[0.4 → 0.5 migration guide](docs/migration/0.4-to-0.5.md).

### Changed

- **Low-severity hardening sweep** (#144): boot logs any data-dir entry it
  skips as a non-tenant directory (an accidentally hidden store no longer
  vanishes silently); GraphQL `first` is clamped to 200 like the MCP tools;
  native TLS uses an explicit config — minimum TLS 1.2, certificate re-read
  per handshake so renewals apply without a restart; the store stamps an
  on-disk format version and refuses a newer one with an actionable error;
  the unused phase-1 `Snapshotter` stub is gone; the bi-temporal accessor is
  one shared `Event.Times()` across every read surface.
- **Projection memory is bounded by the live graph, not cumulative churn.**
  Soft-deleted entities used to keep their full payload in memory forever;
  on a long-lived instance with ephemeral entities (flapping veth interfaces),
  tombstones eventually dominated. The projection now keeps the most recent
  1024 tombstones readable by id (with `deleted: true`) and evicts older ones
  entirely — their history stays in the log via `entity_history`, and the
  `get_entity` not-found message says so. (#140)

### Added

- **The `toise-emit` SDK and conformance kit.** `pkg/emit` is the first public
  Go package: declare entities and relationships, call `State`/`Delete`, and
  the SDK builds the spec-correct OTLP payload — deterministically (sorted
  keys), so the checked-in `fixture_v1.bin` is the published contract: the SDK
  reproduces it byte for byte and Toise's ingest accepts it with zero
  rejections. `pkg/emit/conformance` validates any producer's output against
  the contract in its own CI, without a running Toise — output that passes is
  never rejected per-record. (#142)
- **Maintenance observability with a tenant label.** Every background pass
  (liveness sweep, heartbeat coalescing, retention pruning, snapshots) records
  `toise_maintenance_runs_total{op,outcome,tenant}` and
  `toise_maintenance_last_duration_seconds{op,tenant}` — a single tenant's
  failing or slowing maintenance is no longer hidden inside cross-tenant
  aggregates. The engine's subscriber contract (non-blocking, non-reentrant,
  runs on the commit path) is now documented on `Subscribe`. (#143)
- **Opt-in open producer vocabulary.** `accept_unknown_types` (off by default)
  lets entity and relation types outside the built-in registry through ingest
  and the store, as long as their SHAPE is sound — identity present,
  well-formed key-values. Accepted unknown types are counted
  (`toise_ingest_unknown_type_records_total`) and show as `registered: false`
  in `describe_type`. Identity hashing is type-prefixed, so unknown types are
  first-class identities with no merge ambiguity (ADR 0018/0020 unchanged) —
  and a new producer lot no longer requires a lockstep Toise release. (#141)
- **Liveness survives restarts.** The engine's liveness bookkeeping — producer
  references with their expiry deadlines (ADR 0019) and per-relation deadlines
  — now rides the projection snapshot and is restored at boot, with absolute
  deadlines so downtime counts against them: a producer that died WHILE the
  server was down is swept on the first tick after restart, instead of leaving
  zombie entities the backstop could never reap. Pre-existing snapshots (no
  liveness section) keep reading fine. (#139)
- **GraphQL subscriptions: server-side filters and an in-band gap signal.**
  `entityChanged` and `relationChanged` take a `ChangeFilter` (entity/relation
  type, change classification, structural-only), so a consumer watching one
  thing no longer receives everything. And a consumer that falls behind is
  told: events dropped under backpressure are counted and the next delivered
  event carries `dropped > 0` — re-query state and resume, never a silent gap.
  (#138)
- **`describe_type` MCP tool — the per-type zoom.** For an entity type: its
  registration, live count, the identifying and descriptive attribute keys
  actually observed (with usage counts and example values, bounded sampling),
  the relation types it participates in with directions and empirically
  observed peer types, and example labels. For a relation type: its observed
  endpoint-type shapes with counts, the structural flag, and the
  failure-propagation direction. One call answers "what does a
  network.interface look like HERE?". (#137)
- **`impact_of` MCP tool — the blast radius.** Propagate a hypothetical
  failure of one entity through the graph and get back everything it takes
  down, nearest first, grouped by type, with a one-line summary. Propagation
  follows each relation type's registered dependency direction (a host failing
  takes down what `runs_on` it and its interfaces; connectivity breaks both
  ways; unregistered types propagate conservatively both ways), transitively,
  under the usual budget contract — and accepts `as_of` to ask the question of
  a past graph. (#136)
- **As-of time travel on the read surfaces.** Every graph-reading MCP tool
  (`find_entities`, `get_entity`, `get_neighbors`, `find_path`,
  `telemetry_keys`, `describe_schema`) takes an `as_of` instant (RFC 3339), and
  the GraphQL `entity` / `entities` / `relations` queries take `asOf`: the
  answer is the graph **as it was then** (event-time reading), folded from the
  bi-temporal log. An as-of older than the retention horizon is refused with a
  clear error (those events are pruned — the store now persists the latest
  prune cutoff); the audit "as known at" reading stays on `entity_history`.
  (#135)

## [0.4.0] - 2026-06-10

**The correctness and LLM-querying release.** A full multi-dimensional audit of
the server (46 confirmed findings, every high/medium counter-verified against
the code) drove this release end to end: first the correctness lot that makes
"the log is the source of truth" actually hold under failure, then a product
lane that turns the MCP surface into a precise, budget-aware query layer —
three new tools, edge-aware traversal, and bounded results — plus tenant
security, an ingestion that is finally observable, and maintenance that no
longer stalls ingest. No wire-contract change for producers; a handful of
sharper behaviors are listed in the
[0.3 → 0.4 migration guide](docs/migration/0.3-to-0.4.md). Validated end to end
on a live staging deployment fed by a real agent before tagging.

### Fixed

- **Ingest integrity: the projection can no longer run ahead of the durable
  log.** Batched commits are a staged unit of work — events reach the in-memory
  graph and the subscribers only after the durable append succeeds, so a failed
  flush leaves no phantom state and a producer retry regenerates everything
  (previously a relation lost in a failed flush was never written again).
  Records violating the wire contract (unknown `entity.type`, malformed
  identity) are rejected **per record** via OTLP partial success instead of
  poisoning their whole batch, and removal of an already-cascaded relation is
  the no-op the contract promises instead of a poison pill that failed every
  subsequent export from that producer. (#108, #109, #110)
- **Restarts no longer corrupt the graph.** Projection snapshots omit
  soft-deleted entities (restoring no longer resurrects the dead), and replay
  rebuilds the identity/type indexes from update events — after retention
  pruning, an entity whose first surviving event was an update used to become
  unmatchable, minting permanent duplicates on its next observation. (#106, #107)
- **OTLP `Export` returns proper gRPC status codes**: `InvalidArgument` for
  permanent caller errors (invalid tenant ids, refused tenants),
  `Unavailable` for transient store failures — previously everything surfaced
  as `Unknown`, which spec-compliant exporters treat as non-retryable, silently
  dropping batches the design intends to be retried. (#111)
- **Lifecycle**: the sweep/compaction/snapshot loops are joined before the
  stores close (no more `panic: pebble: closed` when shutdown coincides with a
  maintenance tick); a post-startup OTLP receiver failure now exits the process
  instead of leaving a green `/readyz` over a dead ingest; and a deploy with
  connected streaming clients (MCP SSE, GraphQL WebSocket) exits clean instead
  of failing its shutdown grace. (#112, #130)
- A mis-typed `entity.report.interval` (e.g. a string) is surfaced on the
  dropped-keys path instead of silently disarming the liveness backstop; the
  out-of-order relation buffer is capped and swept; configurations that would
  silently not do what they say (half-set TLS, retention without a compaction
  interval, unknown log level) are rejected at startup. (#115)

### Added

- **Three new MCP tools.** `graph_diff` folds the change log between two
  instants into the net difference — created / deleted / changed, plus a
  first-class *transient* bucket for flapping entities and relations.
  `find_path` finds the shortest relation path between two entities
  (`reachable: false` is an answer, not an error). `telemetry_keys` derives the
  exact join keys that locate an entity's metrics and logs in observability
  backends — own and 1-hop-inherited OTel resource attributes, each with its
  Prometheus-style flattened label form and usage caveats. (#115)
- **Result budgets across the MCP timeline tools.** `recent_changes` and
  `entity_history` exclude heartbeats by default, accept `change_type` and
  `include_heartbeats` filters, bound their output with `limit`, and report a
  digest (`total`, `truncated`, `heartbeats_excluded`, per-type counts) so an
  LLM can narrow without paging blind. `get_neighbors` now tells *how* each
  entity was reached (`via_relation`, `direction`, `depth`). Every tool call
  runs under a 30-second budget, and store reads honor caller cancellation.
  (#115)
- **Ingest is observable**: hot-path Prometheus counters for export outcomes,
  per-record results (handled / ignored / rejected), dropped attribute values,
  tenant rejections, and authentication failures — "is ingest healthy?" now has
  an answer on `/metrics`. (#113)
- **Tenant security.** Bearer tokens can be bound to tenants
  (`TOISE_TENANT_TOKENS` takes `tenant:token` pairs): a scoped token is
  authorized only for its tenant, enforced on the HTTP surfaces (403) and on
  ingest per *resolved* tenant (`PermissionDenied`) — the per-`ResourceLogs`
  `tenant.id` override cannot bypass it. Runtime tenant creation is bounded
  (`tenant_auto_create`, `tenant_allowlist`, `max_tenants`), query surfaces can
  no longer create a tenant by reading it (unknown tenants are a 404), and
  startup warns loudly when a listener is exposed without auth or TLS.
  (#104, #115)
- **`toise-server checkpoint`** — a consistent, per-tenant cold-backup command
  (the operator-facing trigger `Store.Checkpoint` was documented to have), with
  a new Backups page in the user guide. (#115)
- ADR 0026 fixes the reconciliation policy for Resource-borne entities (OTel
  spec PR 5147) ahead of implementation: entity events stay authoritative for
  lifecycle, resource refs associate and may opt-in bootstrap presence. (#105)

### Changed

- **Store maintenance no longer stalls ingestion.** Heartbeat coalescing and
  retention pruning scan on a Pebble snapshot off the append mutex — each
  maintenance tick used to block that tenant's ingest for the duration of a
  full-log scan, growing with history. Pruning also stopped re-marshaling every
  pruned event just to count bytes. (#115)
- The `toise_entities_by_type` metric reports the 50 largest types and folds
  the tail into `other` (the label was producer-controlled and unbounded).
- Tenant stacks open outside the registry's global mutex (one tenant's Pebble
  open no longer blocks every other tenant's requests), with single-flight
  deduplication.
- Internal error details no longer leak to HTTP clients on tenant-resolution
  failures; `/readyz` names the failing tenant.

### Security

- Cross-tenant read/write/create via a client-chosen `X-Scope-OrgID` is closed
  when tenant-scoped tokens are configured; tenant minting is bounded; reading
  can never create. See *Added → Tenant security*. (#104)


## [0.3.0] - 2026-06-08

**The production-readiness and multi-tenancy release.** 0.3.0 turns the phase-1
backend into something deployable in a real, multi-tenant production posture:
native authentication and TLS, operational endpoints and structured logging,
bounded on-disk growth, fast restart, packaged release artifacts, and — the
headline — **per-tenant isolated graphs**. No wire-contract change to the OTLP
producer payload; the only behavioral change for existing deployments is the
on-disk layout (auto-migrated). See the
[0.2 → 0.3 migration guide](docs/migration/0.2-to-0.3.md).

### Added

- **Multi-tenancy: per-tenant isolated graphs.** One Toise instance can now serve
  multiple tenants with fully isolated graphs. Each tenant gets its own
  `{store, projection, change-engine}` stack under `<data-dir>/<tenant>/` (ADR 0025).
  The tenant id is generic and vendor-neutral — read from the `X-Scope-OrgID`
  request metadata (the Mimir/Loki/Tempo/VictoriaMetrics de-facto standard; HTTP
  header on queries, gRPC metadata on ingest) or a `tenant.id` resource attribute,
  falling back to `default`. Ingest routes per `ResourceLogs` (so one OTLP stream
  can carry several tenants); the GraphQL, MCP, and debug-UI surfaces are scoped by
  `X-Scope-OrgID`; the liveness sweep, compaction, and snapshotting run per tenant;
  `/metrics` reports the sum across tenants. A pre-existing single-tenant data
  directory is migrated to `<data-dir>/default/` automatically on first start, and a
  deployment that never sets a tenant id behaves exactly as before. (#95, #100, #101)
- **Native bearer-token authentication and TLS** on the data surfaces. Tokens are
  supplied via the environment only (`TOISE_AUTH_TOKENS`); the gRPC ingest and the
  HTTP query surfaces enforce them when set. TLS is enabled by pointing at a
  cert/key pair. Both are off by default — the trusted-network posture (ADR 0014) is
  preserved. The operational probes and the metrics scrape stay public. (ADR 0024;
  #43)
- **Operational endpoints and structured logging.** `/healthz` (liveness),
  `/readyz` (readiness — checks every tenant store), and a Prometheus `/metrics`
  endpoint sampled at scrape time (entities, relations, events, disk usage,
  retention/pruning and snapshot counters, build info). Logs are structured; the
  level is set with `--log-level`. (#44)
- **Retention pruning** to bound on-disk growth. With `retention_max_age` set, a
  compaction goroutine prunes events older than the horizon while preserving the
  current-state projection (the keep-set is the latest event per live entity).
  Heartbeat coalescing runs alongside it. (ADR 0013; #45)
- **Projection snapshots for fast restart, plus backup/restore.** With
  `snapshot_interval` set, the server periodically writes a projection snapshot into
  the store; on the next start it loads the snapshot and replays only the tail —
  restart time is bounded by snapshot age, not by total history. `Store.Checkpoint`
  produces a consistent, lock-free backup copy. (#49)
- **Packaged release artifacts.** Tag-triggered CI builds static binaries for
  linux/darwin/windows and a distroless OCI image (GHCR); a `Dockerfile` and a
  `deploy/` directory with systemd and docker-compose examples ship in-tree. (#47)
- **Versioned documentation site** at [toise.dev/docs](https://toise.dev/docs)
  (MkDocs Material, deployed per release with mike): user guide, configuration,
  operations, data model, querying, and migration guides. (#91)

### Changed

- **Production HTTP hardening.** A single `--production` flag (or
  `TOISE_PRODUCTION`) locks down the development surfaces at once — GraphQL
  introspection, the `/playground`, and the debug UI — and an `allowed_origins`
  allowlist gates browser WebSocket origins. Each lever is also individually
  configurable. (#48)
- **On-disk layout is now per tenant** (`<data-dir>/<tenant>/`). A pre-existing
  single-tenant data directory is migrated under `<data-dir>/default/`
  automatically on first start. Take a backup before upgrading, as with any
  store-format change. (#95)
- **`toise-probe` emits topology as first-class entities and `connected_to`
  relations** instead of the legacy fabric `adjacent_to`, aligning the bundled
  probe with the current topology model. (#90)

### Security

- Authentication (bearer tokens) and TLS are now available for the ingest and query
  surfaces, and `--production` removes the development affordances from a public
  deployment. Multi-tenant isolation is by `X-Scope-OrgID`; note that a valid token
  may still set any tenant id, so isolation relies on the upstream OTel Collector
  authenticating each client and stamping its tenant (per-token tenant binding is
  future work — see ADR 0025).

## [0.2.0] - 2026-06-08

**A breaking wire-contract release.** 0.2.0 realigns Toise onto the **merged**
OpenTelemetry entity-events specification (`specification/entities/entity-events.md`,
merged 2026-06-04) and removes the transitional relation extension. What changes is
the **wire contract producers emit**; stored event-log data and the GraphQL/MCP
query schemas are unaffected. Toise is pre-1.0/alpha, so this is a clean break with
no compatibility shim — update producers in lockstep. See the
[0.1 → 0.2 migration guide](docs/migration/0.1-to-0.2.md).

### Changed

- **Relationships are embedded-only.** Edges now ride **embedded** on the source
  entity's state event as an `entity.relationships` array (`{ relationship.type,
  entity.type, entity.id }` naming the target); removal is by absence. The engine,
  change taxonomy, and bi-temporality are unchanged — the ingest boundary still
  translates each descriptor into a first-class relation event (ADR 0022). (#69,
  #70, #71, #72, #74)
- **Ingest realigned onto the merged OTel entity-events spec.** Entity events are
  identified by the LogRecord **`EventName`** (`entity.state` / `entity.delete`),
  not an attribute; attribute keys drop the `otel.` prefix and rename
  (`entity.type`, `entity.id`, `entity.description`); the liveness interval is
  **`entity.report.interval` in seconds** (was `otel.entity.interval` in
  milliseconds — a unit fix); the relationship descriptor field is
  `relationship.type`; `entity.id` is typed `map<string,string>`. (#80)
- **Process identity follows the OTel semantic conventions** —
  `{ process.pid, process.creation.time }` so PID reuse across a restart is a new
  process, not a mutated one. (#62)

### Added

- **Layered configuration for `toise-server`** — built-in defaults < YAML file
  (`--config` / `TOISE_CONFIG`) < environment (`TOISE_*`) < flags. Unknown YAML keys
  are rejected; secrets are sourced from the environment only. The flag surface is
  unchanged. (ADR 0023; `docs/operations/configuration.md`;
  `examples/toise-server.yaml`) (#46)
- **GraphQL API reference** — schema, Relay pagination, the bi-temporal
  `eventTime`/`recordedAt`/`asKnownAt` model, worked example queries, and the
  guardrails. (`docs/reference/graphql.md`) (#85)
- **`connected_to` relation type and topology-as-entities** — ports as
  `network.interface` entities linked by `has_interface`, with bare `connected_to`
  adjacency, so edges stay attribute-free under the embedded model. (#71)
- **`graph-viz` example** — a live GraphQL-subscriptions client rendering the graph
  in real time. (#59)
- Architecture decisions: **ADR 0021** (human interfaces live at the edge, not the
  core), **ADR 0022** (the engine stores facts only), **ADR 0023** (layered
  configuration).

### Removed

- **The `entity.relation.*` relation extension** — separate relation LogRecords,
  edge attributes, and the strict-purity routing path are gone. Relationships are
  embedded-only (see *Changed*). (#74)

### Fixed

- **WebSocket subscriptions no longer hit the per-request timeout.** The GraphQL
  subscription upgrade is routed around `http.TimeoutHandler` (which cannot hijack
  the connection), so long-lived subscriptions work. (#57)

## [0.1.1] - 2026-06-02

First real-world validation against the **real senhub-agent** producer, which
surfaced and fixed a silent OTLP ingestion bug.

### Fixed

- **OTLP ingestion now accepts gzip-compressed exports.** The OTLP/gRPC receiver
  did not register the gzip decompressor, so gzip-compressed exports — the OTel
  SDK default, and what the senhub-agent reference producer ships — failed at the
  gRPC transport (`"Decompressor is not installed"`) *before reaching the handler*
  and were silently dropped (the OTel SDK swallows the export error), surfacing
  only as an empty graph. Found connecting the real senhub-agent to a running
  `toise-server`. (#32)

### Changed

- **Tooling:** the lint CI builds golangci-lint from source with the repository's
  Go toolchain (so it tracks the latest Go) and migrates to golangci-lint v2.
  (#34, #37)

## [0.1.0] - 2026-06-02

First tagged release: the phase-1 backend (M0–M8) plus the producer↔consumer
contract converged with the senhub-agent reference producer.

### Added

- **Data model & proto contract** — OTel-aligned entity/relation model with a
  stable logical entity id plus a 128-bit identity hash, typed attribute values,
  a type registry, and a protobuf wire contract generated with buf. (M1; ADR
  0004, 0005, 0006, 0015, 0017)
- **Event log store** — append-only, bi-temporal log on Pebble with secondary
  indexes (by entity, change type, event time), durable `Append`, crash
  recovery, and heartbeat-coalescing retention. (M2; ADR 0007, 0013)
- **Projection & change detection** — in-memory graph rebuilt from the log, with
  the nine-type change taxonomy, **exact identity matching** (immutable ids), and
  structural relation changes flagged high-priority. (M3; ADR 0008, 0018)
- **OTLP ingestion** — an OTLP/gRPC logs receiver that converts entity-event
  LogRecords into change-engine observations: standard `otel.entity.*` nodes and
  the vendor-neutral `entity.relation.*` edge extension. (M4; ADR 0009)
- **GraphQL API** — schema-first gqlgen API with rich descriptions, Relay cursor
  pagination, subscriptions, a complexity limit and per-request timeout, served
  at `/graphql` with a playground at `/playground`. (M5; ADR 0010)
- **MCP server** — a Model Context Protocol server (official Go SDK) exposing six
  typed tools (`find_entities`, `get_entity`, `get_neighbors`, `entity_history`,
  `recent_changes`, `describe_schema`) over stdio and Streamable HTTP at `/mcp`,
  with a sample Claude Desktop config. (M6; ADR 0011)
- **Debug UI** — a minimal, server-rendered HTML view over the same read model
  (dashboard, entity list, entity detail, recent changes) at `/`. (M7; ADR 0012)
- **Demo fixture** — `toise-demo` seeds the "a day in the life of web-server-1"
  24-hour scenario; `docs/demo/` documents the timeline and twelve LLM example
  prompts. (M8)
- **`toise-server`** — single binary wiring the store, projection, OTLP receiver,
  GraphQL, MCP, and debug UI together; loopback by default. Liveness/robustness
  flags: `--liveness-sweep-interval`, `--relation-buffer-ttl`.

### Added — producer↔consumer contract (senhub-agent #185)

- **Producer vocabulary** in the type registry: entities `service.instance`, `db`,
  `network.device`; relations `monitors`, `runs_on` (also `service.instance→host`),
  `routes_via`, `forwards_to`, `adjacent_to`.
- **Vendor-neutral relation extension `entity.relation.*`** with **strict purity**
  (relation records carry no `otel.entity.*`, discriminated by
  `entity.relation.event.type`), designed to map 1:1 onto the future OTel
  relationships standard.
- **Liveness backstops:** explicit `entity_delete`/`relation_delete` primary, plus
  an `otel.entity.interval` / `entity.relation.interval` TTL sweeper; edge liveness
  derived from endpoints (cascade); an out-of-order edge reconciliation buffer.
- **Per-producer reference counting** for entity liveness, keyed by the OTLP
  Resource `service.instance.id`, so multiple agents observing one entity no longer
  flap on a single producer's delete. (ADR 0019)
- **No silent loss at the boundary:** non-scalar attribute values are logged
  (`Warn`) rather than dropped silently; flat scalar maps are the producer contract.
- **Shared conformance fixture** (`internal/ingest/testdata/conformance/`): an
  OTLP/JSON batch ingested by a contract test, the executable interface between
  Toise and producers.

### Changed

- **Exact identity matching supersedes tolerant matching** (ADR 0018, superseding
  ADR 0017): identities are immutable, so a differing identity is a different
  entity. `entity.identity_changed` is retained in the taxonomy but no longer
  emitted by the engine.

### Security

- **No authentication in phase 1** (ADR 0014). All surfaces bind to loopback by
  default and are intended for trusted networks only; the WebSocket subscription
  endpoint enforces an origin check.

[Unreleased]: https://github.com/toise-dev/toise/compare/v0.20.0...HEAD
[0.20.0]: https://github.com/toise-dev/toise/compare/v0.19.0...v0.20.0
[0.19.0]: https://github.com/toise-dev/toise/compare/v0.18.0...v0.19.0
[0.18.0]: https://github.com/toise-dev/toise/compare/v0.17.1...v0.18.0
[0.17.1]: https://github.com/toise-dev/toise/compare/v0.17.0...v0.17.1
[0.17.0]: https://github.com/toise-dev/toise/compare/v0.16.0...v0.17.0
[0.16.0]: https://github.com/toise-dev/toise/compare/v0.15.0...v0.16.0
[0.15.0]: https://github.com/toise-dev/toise/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/toise-dev/toise/compare/v0.13.0...v0.14.0
[0.13.0]: https://github.com/toise-dev/toise/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/toise-dev/toise/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/toise-dev/toise/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/toise-dev/toise/compare/v0.9.2...v0.10.0
[0.9.2]: https://github.com/toise-dev/toise/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/toise-dev/toise/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/toise-dev/toise/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/toise-dev/toise/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/toise-dev/toise/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/toise-dev/toise/compare/0.5.0...v0.6.0
[0.2.0]: https://github.com/toise-dev/toise/compare/0.1.1...0.2.0
[0.1.1]: https://github.com/toise-dev/toise/compare/0.1.0...0.1.1
[0.1.0]: https://github.com/toise-dev/toise/releases/tag/0.1.0
