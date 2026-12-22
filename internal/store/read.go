package store

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/cockroachdb/pebble"
	"google.golang.org/protobuf/proto"

	"github.com/toise-dev/toise/internal/model"
	toisev1 "github.com/toise-dev/toise/proto/toise/v1"
)

// Scan visits every event in append (ingestion) order. It is the primary read
// path for rebuilding the projection at startup. The callback must not retain
// the event beyond the call. A callback error aborts the scan and is returned.
func (s *Store) Scan(fn func(seq uint64, ev model.Event) error) error {
	prefix := []byte(primaryPrefix)
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: prefix, UpperBound: prefixUpperBound(prefix)})
	if err != nil {
		return fmt.Errorf("opening scan iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	for iter.First(); iter.Valid(); iter.Next() {
		seq := seqFromKeySuffix(iter.Key())
		var pe toisev1.Event
		if err := proto.Unmarshal(iter.Value(), &pe); err != nil {
			return fmt.Errorf("decoding seq %d: %w", seq, err)
		}
		if err := fn(seq, model.EventFromProto(&pe)); err != nil {
			return err
		}
	}
	return iter.Error()
}

// ReadByEntity returns, in append order, every event whose entity ID matches id
// (for relation events, either endpoint). The context cancels a long read — the
// query surfaces bound their calls with per-request deadlines.
func (s *Store) ReadByEntity(ctx context.Context, id model.EntityID) ([]model.Event, error) {
	prefix := append([]byte(entityPrefix), append([]byte(id), '/')...)
	return s.readBySeqIndex(ctx, prefix)
}

// ReadByType returns, in append order, every event of the given change type.
func (s *Store) ReadByType(ctx context.Context, ct model.ChangeType) ([]model.Event, error) {
	prefix := append([]byte(typePrefix), byte(ct)) // #nosec G115 -- ChangeType is a small enum (a few dozen values), far below 256
	return s.readBySeqIndex(ctx, prefix)
}

// ReadByTimeRange returns events whose event_time is in [start, end), ordered by
// event_time then sequence. The context cancels a long read.
func (s *Store) ScanByTimeRange(ctx context.Context, start, end time.Time, fn func(model.Event) error) error {
	lower := timeKeyBound(start.UnixNano())
	upper := timeKeyBound(end.UnixNano())
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: lower, UpperBound: upper})
	if err != nil {
		return fmt.Errorf("opening time iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	primary, err := s.newPrimaryReader()
	if err != nil {
		return err
	}
	defer func() { _ = primary.Close() }()

	n := 0
	for iter.First(); iter.Valid(); iter.Next() {
		if err := checkEvery(ctx, n); err != nil {
			return err
		}
		n++
		ev, ok, err := primary.resolve(seqFromKeySuffix(iter.Key()))
		if err != nil {
			return err
		}
		if ok {
			if err := fn(ev); err != nil {
				return err
			}
		}
	}
	return iter.Error()
}

// TimeIndexEntry is one time-index row as the classified scan yields it: the
// event's sequence, and — when the row was written with a class tag — enough of
// its classification to filter without resolving the primary record. Tagged is
// false for rows written before tagging existed; a caller that needs the class
// of such a row must Resolve it, exactly as every caller once did for every row.
type TimeIndexEntry struct {
	Seq        uint64
	ChangeType model.ChangeType
	Structural bool
	Tagged     bool
}

// ScanTimeIndex walks the time index over [start, end) in event-time order —
// newest first when newestFirst is set — WITHOUT resolving primary records.
// This is the read the change tools sit on: a window is dominated by heartbeats
// that the default filters exclude, and excluding an event must not cost a
// random read and a decode of it (#351). The caller resolves the entries it
// actually keeps via Resolve.
func (s *Store) ScanTimeIndex(ctx context.Context, start, end time.Time, newestFirst bool, fn func(TimeIndexEntry) error) error {
	lower := timeKeyBound(start.UnixNano())
	upper := timeKeyBound(end.UnixNano())
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: lower, UpperBound: upper})
	if err != nil {
		return fmt.Errorf("opening time iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	step := func() bool { return iter.Next() }
	valid := iter.First()
	if newestFirst {
		step = func() bool { return iter.Prev() }
		valid = iter.Last()
	}
	n := 0
	for ; valid; valid = step() {
		if err := checkEvery(ctx, n); err != nil {
			return err
		}
		n++
		e := TimeIndexEntry{Seq: seqFromKeySuffix(iter.Key())}
		if v := iter.Value(); len(v) == 1 {
			e.ChangeType = model.ChangeType(v[0] & 0x7f)
			e.Structural = v[0]&0x80 != 0
			e.Tagged = true
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return iter.Error()
}

// Resolve fetches the event behind a sequence yielded by ScanTimeIndex. ok is
// false when the primary record was coalesced or pruned by maintenance — the
// index key deterministically outliving its record never means a live event.
func (s *Store) Resolve(seq uint64) (model.Event, bool, error) {
	return s.resolveSeq(seq)
}

// NewestEventTime returns the event time of the newest event in the log, or
// ok=false on an empty log. One bounded seek on the time index — no state to
// go stale across restarts. It backs the freshness every read answer declares
// (#346): a consumer arbitrating between disagreeing sources needs the source
// to state how current it is, and a source that cannot say gets left out of
// the arbitration.
func (s *Store) NewestEventTime() (time.Time, bool, error) {
	iter, err := s.db.NewIter(&pebble.IterOptions{
		LowerBound: timeKeyBound(0),
		UpperBound: prefixUpperBound([]byte(timePrefix)),
	})
	if err != nil {
		return time.Time{}, false, fmt.Errorf("opening time iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()
	if !iter.Last() {
		return time.Time{}, false, iter.Error()
	}
	key := iter.Key()
	if len(key) < len(timePrefix)+16 {
		return time.Time{}, false, nil
	}
	ns := binary.BigEndian.Uint64(key[len(timePrefix) : len(timePrefix)+8])
	return time.Unix(0, int64(ns)).UTC(), true, nil // #nosec G115 -- inverse of the uint64(eventNano) encoding written by timeKey
}

// ReadByTimeRange returns, in event-time order, every event whose event_time is
// in [start, end). It materializes the whole range; prefer ScanByTimeRange when
// folding (it applies events as they stream, with no intermediate slice), and
// ScanTimeIndex when a filter would discard most of the window.
func (s *Store) ReadByTimeRange(ctx context.Context, start, end time.Time) ([]model.Event, error) {
	var out []model.Event
	if err := s.ScanByTimeRange(ctx, start, end, func(ev model.Event) error {
		out = append(out, ev)
		return nil
	}); err != nil {
		return nil, err
	}
	return out, nil
}

// readBySeqIndex iterates an index prefix and resolves each entry to its event.
func (s *Store) readBySeqIndex(ctx context.Context, prefix []byte) ([]model.Event, error) {
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: prefix, UpperBound: prefixUpperBound(prefix)})
	if err != nil {
		return nil, fmt.Errorf("opening index iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	primary, err := s.newPrimaryReader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = primary.Close() }()

	var out []model.Event
	n := 0
	for iter.First(); iter.Valid(); iter.Next() {
		if err := checkEvery(ctx, n); err != nil {
			return nil, err
		}
		n++
		ev, ok, err := primary.resolve(seqFromKeySuffix(iter.Key()))
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, ev)
		}
	}
	if err := iter.Error(); err != nil {
		return nil, err
	}
	return out, nil
}

// primaryReader keeps primary lookups inside evt/. Get cannot be bounded, so
// a table containing only meta/snapshot above the event tables makes every Get
// read and decompress its whole multi-megabyte snapshot block; an iterator
// with an UpperBound inside evt/ skips that table.
type primaryReader struct {
	iter *pebble.Iterator
}

func (s *Store) newPrimaryReader() (*primaryReader, error) {
	prefix := []byte(primaryPrefix)
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: prefix, UpperBound: prefixUpperBound(prefix)})
	if err != nil {
		return nil, fmt.Errorf("opening primary iterator: %w", err)
	}
	return &primaryReader{iter: iter}, nil
}

func (r *primaryReader) resolve(seq uint64) (model.Event, bool, error) {
	key := primaryKey(seq)
	if !r.iter.SeekGE(key) {
		if err := r.iter.Error(); err != nil {
			return model.Event{}, false, fmt.Errorf("reading seq %d: %w", seq, err)
		}
		return model.Event{}, false, nil
	}
	if !bytes.Equal(r.iter.Key(), key) {
		return model.Event{}, false, nil
	}
	var pe toisev1.Event
	if err := proto.Unmarshal(r.iter.Value(), &pe); err != nil {
		return model.Event{}, false, fmt.Errorf("decoding seq %d: %w", seq, err)
	}
	return model.EventFromProto(&pe), true, nil
}

func (r *primaryReader) Close() error {
	return r.iter.Close()
}

// resolveSeq fetches the event behind an index entry; ok=false means the entry
// is dangling and must be skipped, not failed. The index iterator is pinned to
// a point-in-time view, but a primaryReader opened after the index iterator
// may still see fewer records than the index, so a maintenance batch
// (CoalesceHeartbeats/PruneOlderThan) committing in between leaves visible
// index keys whose primary record is gone. Maintenance is the ONLY deleter of
// primary records and always removes primary+index keys in one atomic batch, so
// a missing primary deterministically means coalesced or pruned history — never
// a live event.
func (s *Store) resolveSeq(seq uint64) (model.Event, bool, error) {
	primary, err := s.newPrimaryReader()
	if err != nil {
		return model.Event{}, false, err
	}
	defer func() { _ = primary.Close() }()
	return primary.resolve(seq)
}

// checkEvery surfaces context cancellation once per batch of iterations: often
// enough to stop a runaway read promptly, rare enough to stay off the hot cost.
func checkEvery(ctx context.Context, n int) error {
	const batch = 1024
	if n%batch == 0 {
		return ctx.Err()
	}
	return nil
}

// timeKeyBound builds a time-index bound key (prefix + event_time nanos) without
// a sequence suffix, for use as an iterator lower/upper bound. The unsigned
// encoding is persisted on the write side, so a negative eventNano wraps above
// every real key — callers must reject pre-epoch instants before getting here.
func timeKeyBound(eventNano int64) []byte {
	return append([]byte(timePrefix), encodeU64(uint64(eventNano))...) // #nosec G115 -- callers reject pre-epoch instants, so the value is non-negative
}

const entityBeforeMaxSteps = 4096

// EntityBefore returns the entity as recorded by the newest entity event
// for id appended strictly before seq. ok is false when no such event is
// within reach (never observed before, pruned, or more than
// entityBeforeMaxSteps index rows to walk).
func (s *Store) EntityBefore(ctx context.Context, id model.EntityID, seq uint64) (model.Entity, bool, error) {
	prefix := append([]byte(entityPrefix), append([]byte(id), '/')...)
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: prefix, UpperBound: entityKey(string(id), seq)})
	if err != nil {
		return model.Entity{}, false, fmt.Errorf("opening entity index iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()

	primary, err := s.newPrimaryReader()
	if err != nil {
		return model.Entity{}, false, err
	}
	defer func() { _ = primary.Close() }()

	n := 0
	for valid := iter.Last(); valid; valid = iter.Prev() {
		if cerr := checkEvery(ctx, n); cerr != nil {
			return model.Entity{}, false, cerr
		}
		if n >= entityBeforeMaxSteps {
			return model.Entity{}, false, nil
		}
		n++
		ev, ok, rerr := primary.resolve(seqFromKeySuffix(iter.Key()))
		if rerr != nil {
			return model.Entity{}, false, rerr
		}
		if !ok {
			continue
		}
		if ev.Entity == nil || ev.Entity.Entity.ID != id {
			continue
		}
		return ev.Entity.Entity, true, nil
	}
	if ierr := iter.Error(); ierr != nil {
		return model.Entity{}, false, ierr
	}
	return model.Entity{}, false, nil
}
