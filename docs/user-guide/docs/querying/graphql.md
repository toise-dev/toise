# GraphQL API

Toise's GraphQL API is the **typed query surface** over the same read model the
MCP tools and debug UI use: the current-state projection plus the bi-temporal
change log. It is designed to be **introspected** — point any GraphQL client at
it and the schema is self-describing. This page is the human-readable companion;
the authoritative schema is
[`internal/graphql/schema.graphql`](https://github.com/toise-dev/toise/blob/main/internal/graphql/schema.graphql)
and the design rationale is
[ADR 0010](https://github.com/toise-dev/toise/blob/main/docs/architecture/adr/0010-graphql-as-primary-query-language.md).

## Endpoint and transports

| | |
| --- | --- |
| HTTP endpoint | `POST` (and `GET`) `http://<listen>/graphql` — default `127.0.0.1:8080` |
| Subscriptions | WebSocket (`graphql-ws`) on the same `/graphql` path |
| Playground | `http://<listen>/playground` (interactive, introspection-backed) |
| Introspection | **enabled** |
| Auth | **off by default** — optional bearer token (`Authorization: Bearer <token>`); keep `listen` on loopback / a trusted network otherwise |

A first query with `curl`:

```sh
curl -s http://127.0.0.1:8080/graphql \
  -H 'content-type: application/json' \
  -d '{"query":"{ entities(first: 5){ totalCount edges{ node{ id type } } } }"}'
```

## Schema overview

### Queries

| Query | Returns | Purpose |
| --- | --- | --- |
| `entity(id: ID!)` | `Entity` | one entity by its logical id (null if unknown) |
| `entities(filter, first = 50, after)` | `EntityConnection!` | current entities, **oldest-first** (ascending ULID), paginated |
| `searchEntities(text!, types, first = 20)` | `EntitySearch!` | find live entities from a fragment of text: display name, identity values, or an identity fingerprint prefix; case-insensitive, ranked exact > prefix > substring, with `total` and `truncated`; text 2 to 128 characters, `first` 1 to 50; live graph only |
| `relations(filter, first = 50, after)` | `RelationConnection!` | current relations, paginated |
| `entityHistory(id!, since, until, asKnownAt, includeHeartbeats = false, first = 100, after)` | `ChangeConnection!` | one entity's change timeline (bi-temporal); heartbeats excluded by default |
| `recentChanges(window = "1h", includeHeartbeats = false, first = 100, after)` | `ChangeConnection!` | changes across all entities within a window; heartbeats excluded by default |
| `groupSummary(key!, inherit = true, includeTypes, excludeTypes, asOf)` | `GroupSummary!` | entities counted per value of one attribute key, with relations within and between groups (see [Grouping](#grouping-the-graph-by-an-attribute)) |
| `graphDiff(from!, to, entityType, relationType, limit = 50)` | `GraphDiff!` | the folded net difference between two instants: created, deleted, changed and transient entities and relations |
| `changeCounts(from!, to, step!, scope, entityType, relationType, groupByScope = false)` | `ChangeCounts!` | counts of change events per time step (1m minimum, 1000 buckets maximum): created, deleted, changed, recreated entities and added, removed, changed relations, with totals, the deletions by `deleteSource` and optional per-scope totals |
| `canonical(id!, asOf)` | `CanonicalGroup` | what is believed to be the same real thing as this entity (null if nothing is) |

### Subscriptions

| Subscription | Stream |
| --- | --- |
| `entityChanged` | `ChangeEvent!` as entity changes are classified |
| `relationChanged` | `ChangeEvent!` as relation changes are classified |

### Mutations

| Mutation | Returns | Purpose |
| --- | --- | --- |
| `annotateEntity(id!, annotations: [AnnotationInput!]!)` | `Annotation!` | merge operator notes onto an entity (an empty value removes a key) |

Toise stays a **read model for producer truth**: graph state enters only through
the OTLP ingestion boundary (see [Ingesting data](../ingestion.md)). The sole
mutation, `annotateEntity`, writes an *overlay* — out-of-band operator notes kept
in a per-tenant sidecar, never mixed into the event log or replay. It requires a
write-capable bearer token (full or tenant-scoped); a read-only token is refused.
Annotations surface on `Entity.annotations`.

### Core types (abridged)

```graphql
type Entity {
  id: ID!              # replica-local logical id (ULID); re-minted after 15 min of
                       # silence, and an identity change yields a DIFFERENT entity.
                       # Carry identityFingerprint between calls, not this.
  identityFingerprint: String!  # names the entity on every replica, across re-mints
  type: String!        # e.g. "host", "process", "network.interface"
  identity: [Attribute!]!
  attributes: [Attribute!]!
  schemaUrl: String!
  deleted: Boolean!    # soft-deleted (history retained)
  annotations: Annotation  # operator overlay, null if none
}

type Annotation {        # operator notes — an overlay, NOT producer truth
  values: [AnnotationEntry!]!   # entries sorted by key
  author: String
  updatedAt: String      # RFC 3339
}

type Relation {
  id: ID!
  type: String!        # e.g. "runs_on", "has_interface", "connected_to"
  fromId: ID!
  toId: ID!
  fromFingerprint: String  # identityFingerprint of each end: the same on every
  toFingerprint: String    # replica, so join relations to entities on these
  attributes: [Attribute!]!
  structural: Boolean! # add/remove is significant (alertable)
}

type ChangeEvent {
  id: ID!
  changeType: ChangeType!   # see the change taxonomy below
  eventTime: String!        # when the producer observed it (RFC 3339)
  recordedAt: String!       # when Toise recorded it (RFC 3339)
  changedKeys: [String!]!
  entity: Entity            # set for entity events
  relation: Relation        # set for relation events
}

type CanonicalGroup {    # read-time identity overlay — derived, never stored
  aliases: [CanonicalMember!]!  # sorted by id, never includes the entity queried
  links: [SameAsLink!]!         # the same_as edges that justify the group
}

type CanonicalMember { id: ID!, type: String!, label: String! }
type SameAsLink { from: ID!, to: ID!, confidence: Float!, basis: String! }

type Attribute { key: String!, value: String!, type: ValueType! }  # ValueType: STRING|INT|DOUBLE|BOOL
```

`ChangeType` is the Toise change taxonomy: `ENTITY_CREATED`, `ENTITY_DELETED`,
`ENTITY_IDENTITY_CHANGED`, `ENTITY_ATTRIBUTE_UPDATED`, `ENTITY_STATE_CHANGED`,
`ENTITY_UNCHANGED`, `RELATION_ADDED`, `RELATION_REMOVED`,
`RELATION_ATTRIBUTE_CHANGED`.

!!! warning "`ENTITY_IDENTITY_CHANGED` is never emitted"
    Under exact identity matching an identity change *is* a different entity, so
    the engine has no reason to produce it. The value is retained only to replay
    logs written before that rule and cannot be removed without breaking them.
    Do not write a handler waiting for it.

!!! note "Attribute values are stringly-typed on the wire"
    Every `Attribute.value` is a string; read `Attribute.type` to interpret it
    (`"8"` with `type: INT` is the integer 8). This keeps the heterogeneous
    attribute map representable in GraphQL.

## Pagination (Relay-style)

All list queries use Relay cursor pagination. Pass `first` (page size) and
`after` (an opaque cursor); read `pageInfo` to continue:

```graphql
query FirstPage {
  entities(filter: { type: "host" }, first: 50) {
    totalCount
    edges { cursor node { id type } }
    pageInfo { hasNextPage endCursor }
  }
}
```

Fetch the next page by passing the previous `pageInfo.endCursor` as `after`:

```graphql
query NextPage($cursor: String!) {
  entities(filter: { type: "host" }, first: 50, after: $cursor) {
    edges { node { id type } }
    pageInfo { hasNextPage endCursor }
  }
}
```

`totalCount` is the count across all pages for the given filter. Default page
sizes: `50` for `entities`/`relations`, `100` for
`entityHistory`/`recentChanges`.

## Bi-temporality — `eventTime` vs `recordedAt`

Every `ChangeEvent` carries two times:

- **`eventTime`** — when the producer observed the fact (from the producer); the
  fact became true at some point before it, within the producer's collection
  interval.
- **`recordedAt`** — when Toise recorded it. The two differ for late or
  retroactive events.

Query history in **eventTime space** (reality) by default; switch to the **audit
view** ("what did Toise know at instant T?") by passing `asKnownAt`:

```graphql
# Reality: the entity's timeline between two real-world instants.
query Timeline {
  entityHistory(id: "01JABC...", since: "2026-06-01T00:00:00Z", until: "2026-06-02T00:00:00Z", first: 100) {
    edges { node { changeType eventTime recordedAt changedKeys } }
    pageInfo { hasNextPage endCursor }
  }
}

# Audit: only events Toise had already recorded by 2026-06-01T12:00:00Z.
query AsKnownAt {
  entityHistory(id: "01JABC...", asKnownAt: "2026-06-01T12:00:00Z") {
    edges { node { changeType eventTime recordedAt } }
  }
}
```

## Example queries

**An entity and its incident relations** (Toise has no `Entity.relations` field;
query both directions via `relations`):

```graphql
query EntityWithEdges($id: ID!) {
  entity(id: $id) { id type attributes { key value type } }
  outgoing: relations(filter: { fromId: $id }) { edges { node { type toId structural } } }
  incoming: relations(filter: { toId: $id })   { edges { node { type fromId structural } } }
}
```

**Join relations to entities on fingerprints.** An `id` belongs to the replica
that answered; two pages read from two replicas, or an entity re-minted after a
silence, give ids that do not match. `fromFingerprint` and `toFingerprint`
carry the `identityFingerprint` of each end, on every relation the API returns:
`relations`, `ChangeEvent.relation` and the `graphDiff` lists. In a diff, an end
created and deleted inside the window is still named. They are null only when
the replica that answers does not know that end.

```graphql
query Edges {
  entities(first: 500) { edges { node { identityFingerprint type } } }
  relations(first: 500) { edges { node { type fromFingerprint toFingerprint } } }
}
```

**Leave types out on the server.** `EntityFilter.excludeTypes` drops entities of
the listed types, and `RelationFilter.excludeEndpointTypes` drops relations with
either end of one of them. Both apply before paging, so every page of `first`
is full and `totalCount` counts what you will draw:

```graphql
query Drawable {
  entities(filter: { excludeTypes: ["host.service"] }, first: 200) {
    totalCount
    edges { node { identityFingerprint type } }
    pageInfo { endCursor hasNextPage }
  }
  relations(filter: { excludeEndpointTypes: ["host.service"] }, first: 200) {
    totalCount
    edges { node { type fromFingerprint toFingerprint } }
  }
}
```

To show how many items a filter hides, ask for the count alone:
`entities(filter: { type: "host.service" }, first: 0) { totalCount }`.

**Recent structural churn across the fleet:**

```graphql
query Recent {
  recentChanges(window: "24h", first: 50) {
    edges {
      node {
        changeType eventTime
        entity { type identity { key value } }
        relation { type fromId toId }
      }
    }
  }
}
```

`window` is a Go duration string (`"15m"`, `"2h"`, `"24h"`) and defaults to
`"1h"`, and `entity.unchanged` heartbeats are excluded unless
`includeHeartbeats: true` — both matching the MCP `recent_changes` tool, so the
same window gives the same answer on either surface.

**Subscribe to live changes** (WebSocket, `graphql-ws` subprotocol, on
`ws://127.0.0.1:8080/graphql`):

```graphql
subscription {
  entityChanged { changeType eventTime entity { id type } }
}
```

## Grouping the graph by an attribute

A graph too large to draw opens better on a summary. `groupSummary` groups the
entities by the value of one attribute key, such as a site or a team key, or
`service.namespace`, and counts:

- for each group: the entities, how many carry the value themselves (`direct`),
  the count per type, and the relations with both ends inside the group;
- for each pair of groups: the relations from one to the other, per relation
  type (`links`).

The counts add up: the groups' `count` sum to `totalEntities`, and the groups'
`internalRelations` plus the links' `count` sum to `totalRelations`. The group
without a value (`""`) comes last. Every spelling of a renamed governance key is
read, so data written before a rename lands in the same group.

```graphql
query Namespaces {
  groupSummary(key: "service.namespace", excludeTypes: ["host.service"]) {
    totalEntities totalRelations
    groups { value count direct internalRelations byType { type count } }
    links { from to count byType { type count } }
  }
}
```

**Inheritance.** By default (`inherit: true`), an entity without the value takes
it from what it is placed on: a process from the host it runs on, an interface
from its device. The placement relations are `runs_on`, `scheduled_on`,
`installed_on`, `bound_to` and `listens_on` (toward their target), and
`has_interface` and `has_route` (toward their source). A dependency never
carries a value: a client does not land on its server's site. An entity's own
value always wins; between two parents with different values, the one with the
smaller `identityFingerprint` wins, so the answer is the same on every replica
and every call. `direct` tells the carried values from the inherited ones.

**Type filters count, they do not regroup.** Membership is decided on the whole
graph; `includeTypes` and `excludeTypes` only choose what is counted. Hiding
hosts does not move the processes that run on them out of their site. A relation
is counted when both of its ends are. `asOf` reads the graph at a past instant.

The MCP tool `group_summary` gives the same numbers.

## Aliases — when one machine is observed twice

Two producers can describe the same real machine from different vantage points:
a hypervisor reports a `compute.vm`, an in-guest agent reports a `host`. Neither
knows the other's identifier, so Toise stores **two entities** — and it keeps
storing two, because merging them would destroy the ability to say which
producer saw what.

When a producer *can* justify the link, it asserts it as a `same_as` edge
carrying a `confidence` and a `basis` (the evidence — `hyperv-kvp`,
`serial_match`). That edge is producer truth, stored like any other. What Toise
derives at read time is the grouping:

```graphql
query WhoElseIsThis($id: ID!) {
  entity(id: $id) { type identity { key value } }
  canonical(id: $id) {
    aliases { id type label }
    links { from to confidence basis }
  }
}
```

`canonical` is null when nothing qualifies — an entity that is only itself has
no group. Otherwise `aliases` holds every entity reachable over `same_as` edges
at or above the server's `identity_confidence_threshold` (default `0.9`),
**transitively**: if A is B and B is C, then C is in A's group even though no
producer asserted A = C. `links` shows the edges that justify it, so a consumer
can always see *why* two things were grouped and decide it disagrees.

Below-threshold evidence stays in the graph — query it with
`relations(filter: { type: "same_as" })` — but collapses nothing. A wrong merge
answers confidently about the wrong machine, which is worse than a visible gap.

Two properties worth knowing:

- **The group is symmetric.** `same_as` is stored as a directed edge, but asking
  from either end returns the same group.
- **`asOf` applies.** A group is derived from edges, and edges change; reading
  `canonical(id: $id, asOf: "…")` gives the belief as it stood then, not today's
  belief projected backwards.

The MCP surface exposes the same overlay on `get_entity`, computed by the same
walk against the same threshold, so both surfaces answer identically. See
[ADR 0020](https://github.com/toise-dev/toise/blob/main/docs/architecture/adr/0020-weighted-multi-source-identity.md).

### Bridging a re-key — and why the edge then reads as absent

A producer changing how it spells an entity's identity can emit a `same_as`
between the old identity and the new one, so the two timelines stay joinable
without anything being merged. It is the honest way to survive a re-key: history
is never rewritten, and a dated read at the cutover shows both entities *and* the
link between them.

!!! warning "The bridging edge disappears from the current view, by design"
    Once the old entity is gone, the cascade removes every edge touching it —
    including the bridge. So after the cutover,
    `relations(filter: { type: "same_as" })` returns **nothing**, and
    `canonical` on the surviving entity returns null.

    That is correct behaviour, not a lost edge: an edge to a deleted entity is
    meaningless in the present. But someone verifying a migration with the
    obvious query will read zero and conclude nothing was ever emitted. **Verify
    with a dated read at the cutover instant instead:**

    ```graphql
    query BridgeAtCutover($t: String!) {
      relations(filter: { type: "same_as" }, asOf: $t) {
        edges { node { fromId toId attributes { key value } } }
      }
    }
    ```

## Guardrails and limits

The server is hardened against expensive or hostile queries:

| Guard | Default | Behaviour |
| --- | --- | --- |
| Query complexity | `1000` | requests above the analyzed-complexity cap are rejected |
| Per-request timeout | `10s` | `POST`/`GET` exceeding it get HTTP `503` with a plain-language message (subscriptions are exempt — they are long-lived) |
| WebSocket origin | same-origin | browser cross-origin upgrades are refused unless the Origin is allow-listed; non-browser clients (no `Origin`) are allowed |

The timeout message is deliberately actionable:

```json
{"errors":[{"message":"query timed out: narrow your selection, lower first:, or split it into smaller queries"}]}
```

To stay within limits: request only the fields you need, keep `first` modest and
page with `after`, and split very large traversals into successive queries.

## See also

- [MCP for AI assistants](mcp.md) — the LLM-facing surface over the same read
  model.
- [Ingesting data](../ingestion.md) — how state enters Toise.
- [Data model](../data-model.md) — entities, relations, and the change taxonomy.
