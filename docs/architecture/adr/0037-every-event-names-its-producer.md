# 37. Every event names its producer

- Status: Accepted
- Date: 2026-12-14
- Extends: [ADR 0019](0019-per-producer-reference-counting.md) (per-producer
  references) and [ADR 0005](0005-bi-temporal-event-model.md) (the event envelope)

## Context

Who asserts an entity or an edge has lived only in the change engine's live
reference table, keyed by producer (`service.instance.id`) and method. The log
did not record it. Three consequences followed:

- an as-of read could not say who asserted a thing at that instant, and
  withheld `asserted_by` rather than answer with today's table;
- two replicas could disagree on anything derived from producers, because only
  the node that received an export knew who sent it;
- a restart forgot it, except for the live references carried in the snapshot.

The clone check (one `host.id` reported by several agents) is the case that
forced the question: it can only run on the node that received the exports.

## Decision

Every entity and relation event carries the `producer` of the observation that
wrote it: a new optional protobuf field (`EntityEvent.producer = 12`,
`RelationEvent.producer = 11`).

- An observed change, heartbeat or producer deletion names the observing agent.
- A liveness expiry of an entity names the producer that went silent, as its
  `scope` already names the method.
- Toise's own acts name nobody: a cascade removal, and a relation expiry.
- An agent that sent no identity leaves it empty.
- Snapshots do not carry it. The live references are already in the snapshot's
  liveness section, and a synthetic snapshot event is not an observation.

An as-of read now names the producers whose latest event about the thing falls
within the 15 minutes before the instant (`projection.PastAssertionWindow`), and
the methods recorded on those events. The window is part of the answer, because
a producer that stops asserting a thing without deleting it writes no event: the
log can only say who spoke recently. The provenance sentence states the rule,
and counts the speakers in the window whose events carry no producer.

Only a graph folded for an as-of read keeps this bookkeeping; the live graph
answers from the engine's references as before.

## Cost, measured on production on 14 December 2026

Volume over 24 hours, heartbeats included, on the three tenants read: 85,773
events (4,156, 11,399 and 70,218).

Encoding nine samples of 200 real events with and without a 36-byte producer:

| | Without | Added per event |
|---|---|---|
| Raw protobuf | 443 to 467 B | 39 B (8 to 9 %) |
| Snappy, 4 KiB blocks (the store) | 157 to 186 B | 25 to 42 B (13 to 20 %) |
| zstd (shipped segments) | 73 to 91 B | 8 to 23 B (11 to 27 %) |

The producer was drawn per host, one distinct value per machine: an upper bound.

In the store, that is about 0.95 GB a year at today's volume, against about
5.2 GB for the log itself; 9.4 GB at ten times the volume, 94 GB at a hundred.
Decoding measured 1.7 to 2.0 µs per event with or without the field (0 to 6 %,
within noise). Snapshots are unchanged. Memory is unchanged on the live graph.

A field per commit batch instead of per event would cost under one byte per
event (batches measured at 67 events or more), at the price of a new record type
and a join on every read. Rejected for that reason.

## Consequences

- `asserted_by` and `collected_by` on an as-of read are answered from the log,
  never from the live table. Events written before this version carry no
  producer: the provenance sentence counts them rather than guessing.
- Rolling back is safe: an older build ignores the unknown field, and the
  events written meanwhile keep it on disk for the next upgrade.
- Nothing is backfilled.
- Derived checks that need the producer (the clone check) can now be rebuilt
  from the log on every replica. The clone check reads the heartbeats of each
  agent's own `service.instance` (identity equal to the producer) within 30
  minutes of the newest event, and that instance's `runs_on` edge from the
  graph state to find its own host: the log does not record which machine an
  event came from, an unchanged edge writes no event, and a host described by
  a hypervisor or a probe must not count. The window is read from the log tail
  at start-up, with or without a snapshot; an agent whose own host cannot be
  read is indeterminate, never a conflict.
