# Backups

Toise's state is the per-tenant event log under `--data-dir`. Two mechanisms cover it:

## Cold backup: `toise-server checkpoint`

```bash
toise-server checkpoint --data-dir /var/lib/toise/data /backups/toise-2026-06-10
# or resolve data_dir from the server's config file:
toise-server checkpoint --config /etc/toise/toise-server.yaml /backups/toise-2026-06-10
```

Takes a consistent copy of **every tenant** into `<destination>/<tenant>/`. Each checkpoint directory is a complete, openable data dir: point a `toise-server` at it (or copy it back) to restore.

The data dir resolves exactly like the server's: defaults, then the config file (`--config` or `TOISE_CONFIG`), then `TOISE_DATA_DIR`, then `--data-dir`.

The command opens the stores **read-only** and refuses to run against a data dir that does not exist or holds no tenant stores — a typo'd path errors out instead of silently backing up a freshly created empty store.

Run it **while the server is stopped** — a running server holds the Pebble lock and the command fails cleanly rather than producing a torn copy.

## Scheduled online backups: `backup_dir` + `backup_interval`

For a **running** server, set `backup_dir` and `backup_interval` (off by default) to checkpoint every tenant on a cadence — Pebble's lock-free online checkpoint, so no downtime:

```
backup_dir: /var/lib/toise/backups
backup_interval: 1h
```

Each run writes `<backup_dir>/<UTC-timestamp>/<tenant>/` — a complete, openable data dir per tenant. Sync `backup_dir` **off-node** (rsync/object-store) and rotate it; Toise writes, it does not prune or ship. This is the in-process complement to the `checkpoint` subcommand (which needs the server stopped). Failures are logged per tenant and never interrupt serving (ADR 0029).

## Continuous log shipping: `log_shipping_dir` + `log_shipping_interval`

A scheduled checkpoint copies the **whole** store each run; its recovery point is one `backup_interval`. **Log shipping** is the finer-grained complement: on a cadence it exports only each tenant's **new event-log tail** since the last ship, as an immutable segment — so the recovery point collapses to one `log_shipping_interval` (seconds, if you want), at a fraction of the bytes.

```
log_shipping_dir: /var/lib/toise/segments
log_shipping_interval: 30s
```

Each run writes `<log_shipping_dir>/<tenant>/<from>-<to>.seg`, contiguous by sequence. The cursor is **derived from the destination itself** (the highest shipped sequence), so it needs no local state and a restart or crash never duplicates or skips a segment. The directory may be a **mounted object-store bucket, an NFS export, or an rsync staging dir**. Off by default; failures are logged per tenant and never interrupt serving.

### Ship to S3 (or any S3-compatible store)

Instead of a directory, ship straight to an S3-compatible object store — **AWS S3, MinIO, Ceph, R2, …, one config shape** (the native client, no extra deployment). Set the bucket to select it; keys come from the environment (never the config file or a flag):

```
log_shipping_interval: 30s
log_shipping_s3_endpoint: s3.amazonaws.com      # host[:port], no scheme; e.g. minio.internal:9000 on-prem
log_shipping_s3_bucket: toise-segments
log_shipping_s3_region: us-east-1               # optional; ignored by many compatible stores
log_shipping_s3_prefix: prod/                   # optional key prefix
log_shipping_s3_use_ssl: true                   # default
```
```
TOISE_LOG_SHIPPING_S3_ACCESS_KEY=...
TOISE_LOG_SHIPPING_S3_SECRET_KEY=...
```

Same segment layout (`<prefix>/<tenant>/<from>-<to>.seg`), same sink-derived cursor, same restore path. Pick a directory **or** a bucket, not both.

!!! warning "A segment is the event log in the clear"

    A segment carries every entity, identity and relationship the tenant has,
    verbatim. `log_shipping_s3_use_ssl` defaults to `true`; turning it off sends
    all of that readable to whoever is on the path, and nothing fails while it
    happens — the segments arrive exactly as asked. The server warns at startup
    when shipping is unencrypted to anything but loopback, and the warning says
    whether the endpoint is a public address. Point the endpoint at a link you
    trust, or leave TLS on.

### Bounding the shipping target: base segments

By default nothing ever removes a shipped segment, because a restore needs an unbroken chain from sequence 0: the target grows for as long as the server runs. `log_shipping_retention` turns on **base segments** to bound it:

```
log_shipping_interval: 30s
log_shipping_retention: 168h        # 7 days, the recommended value
log_shipping_base_interval: 24h     # the default
```

Every `log_shipping_base_interval`, right after a successful ship, Toise writes `<tenant>/base-<sequence>.seg.zst`: the tenant's local event log up to the last shipped sequence, plus the local prune horizon. It then reads the base back and decodes it in full; only after that does it delete anything. The deletion cut is the **newest base that is at least `log_shipping_retention` old**: every segment ending at or before that base's sequence, and every older base, is removed. If no base is old enough yet, nothing is deleted. Any failure along the way deletes nothing more, is logged, and never interrupts shipping.

- The depth kept in the target is between `log_shipping_retention` and `log_shipping_retention` plus `log_shipping_base_interval`.
- A restore starts from the newest base, then requires the segments to chain exactly from that base's sequence. The history it yields is whatever the source still held when the base was written: if the source had pruned events (`retention_max_age`), it starts at the source's prune horizon at that moment, which is the cut of its last pruning pass; otherwise it is complete.
- The default `0` keeps today's behavior: no base is written and nothing is ever deleted.
- **Never add a lifecycle or expiry rule on the bucket.** A restore refuses a gap, so an object removed behind Toise's back breaks the chain. Let Toise do the deleting.

### Watching the shipper

A shipping failure is logged and never interrupts serving, so a shipper can stop without anything else noticing. These series say whether segments actually leave, per tenant:

| Metric | Meaning |
|---|---|
| `toise_logship_segments_total{tenant}` | segments written to the target; one per pass that found new events |
| `toise_logship_events_total{tenant}` | events carried by those segments |
| `toise_logship_last_shipped_timestamp_seconds{tenant}` | when the last segment was written, on this replica's clock |
| `toise_maintenance_runs_total{op="logship",outcome,tenant}` | every pass, `ok`, `error`, or `canceled` when a shutdown cut it; `canceled` only moves during shutdown, after the last scrape, so it is not seen in operation |

Alert on `time() - toise_logship_last_shipped_timestamp_seconds` above a few `log_shipping_interval`, and on any increase of `toise_maintenance_runs_total{op="logship",outcome="error"}`. A pass with nothing new does not move the timestamp, so the age alert also fires when every producer of a tenant has gone quiet: then nothing new needs shipping, and the silence is worth knowing about for its own sake.

The `toise_logship_*` series exist only on a replica that ships, and only once a tenant has shipped a segment since start. A shipper that never ships anything after a restart therefore leaves no series for the age alert to read: on the replica that ships, also alert on `absent(toise_logship_last_shipped_timestamp_seconds)` held for a few intervals.

Shipping and the cold/scheduled checkpoint are complementary: the checkpoint is a coarse, instantly-openable full copy; the segments are a fine-grained, append-only tail. Keep both for a small RPO **and** a fast restore.

## Restore (runbook)

1. Stop the server (or start a fresh node).
2. Choose a backup: a timestamped dir under `backup_dir`, or a `checkpoint` destination. It already has the `<tenant>/` layout of a data dir.
3. Point the server at it: `toise-server --data-dir <backup>` (or copy it to the data dir). On start the projection **rebuilds by replaying the log** (a snapshot inside accelerates it; an unreadable one falls back to full replay).
4. The live graph re-converges from producers within one heartbeat interval; history/time-travel is whatever the restored log holds.

### Restore from shipped segments

Shipped **segments** reconstruct the log directly — the low-RPO path. With the server stopped, replay them into a **fresh** data dir. `restore-log` reads the **configured shipping target** (the `log_shipping_dir`, or the **S3 bucket** when one is set — the same `TOISE_LOG_SHIPPING_S3_*` env), so no `--from` is needed; pass `--from <dir>` only to read a local copy (a mirror, or a directory of segments):

```bash
# restore from the configured target (S3 or log_shipping_dir):
toise-server restore-log --config /etc/toise/toise-server.yaml --data-dir /var/lib/toise/restored
# or from an explicit local directory of segments:
toise-server restore-log --from /var/lib/toise/segments --data-dir /var/lib/toise/restored
# one tenant only:
toise-server restore-log --from /var/lib/toise/segments --data-dir /var/lib/toise/restored --tenant acme
```

It replays each tenant's contiguous segments and re-appends the events into a new per-tenant store, faithfully reconstructing the log (the event/recorded timestamps ride on the events, so history and time-travel are preserved); the projection rebuilds on the next start. When the restore starts from a base segment, the restored store records the base's prune horizon, so an as-of read before the history it holds is refused explicitly. It **refuses to write into a data dir that already holds events**, so it never clobbers or duplicates an existing log — always restore into an empty/new directory, then point the server at it. Default restores every tenant found at the source.

Segments are fetched **32 at a time** and applied in order; the whole chain is checked from the segment names before the first event, so a missing segment fails the restore at once. From 0.27 the shipper also writes a **head marker** (`<tenant>/head`) recording the last sequence it shipped, so a chain that ends early — its last segments lost — fails the restore too, naming the missing range. A target written before 0.27 has no head marker: the restore says so, and a lost end of chain cannot be detected there. **On a target that 0.27 or later has shipped to, that warning means the marker itself was lost**, possibly with the end of the chain: treat the restore as failed and investigate the target.

Each tenant's restore prints one line saying what history it holds: `history from <time>` when the source had pruned what came before, `history complete from <time>` otherwise. A restore that fails removes the tenant directory it created, so it can be run again as is; a directory that existed before is never touched.

**Check a restore** by comparing, per type, the number of entities and relations (`describe_schema`) on the source and on a server started on the restored directory, read right after it starts. Do not compare event counts once bases are involved: a base holds the source's log as it was, with heartbeats already coalesced, while `toise_events_total` counts every event ever appended; the two match only on a target with no base. Segments are small, so a restore from an object store is bound by request latency rather than bandwidth: raise `--fetches` (up to 256) for a distant bucket. Each slot may hold one decoded segment in memory.

!!! warning "Restore with 0.26 or later once 0.26 has shipped to the target"
    From 0.26 on, segments are written compressed (`.seg.zst`) and the target
    may hold base segments. A server **older than 0.26** reads neither: on a
    target that holds only those, it finds no segments; on a target where an
    older version shipped first and 0.26 continued, it restores the older,
    uncompressed part of the log, stops where 0.26 took over, and **reports
    success**. Always run `restore-log` with 0.26 or later on such a target.

## High availability

Toise is single-writer and the live graph is **derivable** (producers re-assert every heartbeat), so read HA needs no clustering: run **N identical instances** behind a load balancer, each ingesting the same OTLP fan-out and rebuilding its own projection (the "run two Prometheus" pattern). Point live queries at any replica; point **history/time-travel** queries at a node backed by the durable log. No Raft, no ring (ADR 0029).

### Shipping from every replica

Each replica numbers its own event log, so a segment chain belongs to one replica. **Never point two replicas at the same segment prefix**: each derives its cursor from the highest sequence already in the target, and the result is a mixed chain that a restore refuses. A replica that does not ship is not backed up at all.

To back up every replica, give each its own `log_shipping_s3_prefix` in the same bucket, and restore from whichever chain is freshest. The target then holds one copy per replica; bound it with `log_shipping_retention`.

Operator annotations travel through the same target, under `<prefix>/annotations/`, and replicas converge on them by meeting there. With one segment prefix per replica they would no longer meet, so set `log_shipping_s3_annotations_prefix` to one shared value on every replica:

```
# replica A                                 # replica B
log_shipping_s3_prefix: replica-a           log_shipping_s3_prefix: replica-b
log_shipping_s3_annotations_prefix: shared  log_shipping_s3_annotations_prefix: shared
```

Each sync pass pushes every annotation the replica holds that the shared prefix lacks, so after a switch the new prefix receives everything the syncing replicas hold. An annotation that exists only under the old prefix, because the replica that wrote it no longer syncs, is not carried over.

### What replicas agree on — and what they legitimately do not

Two replicas of the same fan-out **converge on stable topology**: hosts,
interfaces, routes, containers, listeners and their edges end up identical,
because every producer re-asserts them each heartbeat and both replicas hear the
same assertions.

They do **not** necessarily agree, at any given instant, on
**connection-derived edges** (`depends_on`). Those are removed by absence per
source: each producer re-emits its full current connection set, and an edge a
sample momentarily misses disappears and comes back a cycle later. Two replicas
are independent consumers with no coordination on the data path — deliberately
(ADR 0029) — so an edge whose presence flickers between producer cycles can be
present on one replica and absent on the other, in both directions, with neither
replica wrong. Observed in production: a handful of loopback `depends_on` edges
differing while the 87 `network.endpoint` entities were byte-identical on both
sides — the replicas agreed on *which endpoints exist*, and differed only on
*who currently depends on four of them*.

!!! warning "Comparing two replicas: two traps"
    **Never diff relation (or entity) ids across replicas.** Logical ids are
    ULIDs minted independently *by each instance*, so an id-based diff reports
    every edge as different — hundreds of false divergences on a healthy pair.
    Compare **identities** (the `identity` key/value sets, and for relations the
    identity pair of their endpoints).

    **Never compare `depends_on` at an instant.** Compare the stable types, or
    compare connection edges over a window (`graph_diff`) rather than a
    snapshot. A steady small `depends_on` gap with identical `network.endpoint`
    sets is the flicker described above, not data loss; the signal that would
    actually indicate loss is a gap in the *stable* types or in the endpoint
    entities themselves.

**RPO/RTO.** With scheduled backups, the recovery-point is at most one `backup_interval` (plus your off-node sync lag); **log shipping shrinks the recovery point to one `log_shipping_interval`** (seconds-scale) at a fraction of the bytes. Recovery-time is a process start plus the projection rebuild (bounded by one heartbeat window for the live graph). A read replica that is already running has effectively zero RTO for live queries.

## Scaling: many tenants

Each tenant is an isolated stack — its own event log **and** its own in-memory projection (ADR 0025). The projection (a graph per tenant in RAM) is the cost that bounds how many tenants a node holds, so Toise scales tenants by **a per-node cap plus horizontal sharding**, not by collapsing tenants into one store (ADR 0029).

- **Cap per node:** `max_tenants` caps the open stacks on a node; creation beyond it is refused. Watch the `toise_tenants_open` gauge against it for capacity planning.
- **Shard across nodes:** give each node a disjoint `tenant_allowlist` and route requests by `X-Scope-OrgID` at the gateway so each tenant lands on the node that owns it (the "tenants partitioned across instances" pattern). No ring, no coordination.
- **Durability makes re-sharding cheap:** with the durable log shipped off-node, a tenant moved to another node (or recovered after a node loss) is a reassignment plus a replay — not a data migration.

```
# node A
max_tenants: 200
tenant_allowlist: acme,globex,initech,...
# node B
max_tenants: 200
tenant_allowlist: umbrella,soylent,...
```

Size the per-node cap from available RAM and your typical per-tenant graph size; the gauge tells you the live headroom.

## Live restart acceleration: projection snapshots

`--snapshot-interval` (default `5m`) periodically writes a projection snapshot *inside* the store so a restart replays only the tail; a final one is written at graceful shutdown. It is a restart optimization, not a backup: it lives in the same directory it would have to protect.

An unreadable snapshot never blocks startup: the server logs a warning and **falls back to a full replay** of the log (the source of truth), then writes a fresh snapshot. To clear a bad snapshot explicitly — stopping the warning — run, with the server stopped:

```
toise-server drop-snapshot --data-dir /var/lib/toise/data
```

It deletes every tenant's snapshot without touching the event log; the next start rebuilds the projection by full replay.

## What to back up

| Concern | Answer |
|---|---|
| Scope | the whole `--data-dir` (all tenants), or per-tenant checkpoint dirs |
| Consistency | guaranteed by the checkpoint (atomic at a sequence) |
| Restore | start `toise-server --data-dir <checkpoint>` — the projection rebuilds by replay |
| Frequency | the log is append-only; back up at the cadence your retention window requires |
