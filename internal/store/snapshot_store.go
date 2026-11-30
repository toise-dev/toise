package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/cockroachdb/pebble"
	"google.golang.org/protobuf/proto"

	"github.com/toise-dev/toise/internal/model"
	toisev1 "github.com/toise-dev/toise/proto/toise/v1"
)

// snapshotKey holds the latest projection snapshot inside Pebble, so a consistent
// store copy (Checkpoint) includes it. The value is: an 8-byte big-endian
// reference sequence, then length-delimited (uint32 + bytes) marshaled events,
// then optionally the livenessSentinel length prefix followed by one
// length-delimited opaque liveness blob (#139). Snapshots written before the
// liveness section simply end after the events and read fine.
var snapshotKey = []byte("meta/snapshot")

// livenessSentinel is an impossible event length marking the liveness section.
const livenessSentinel = uint32(0xFFFFFFFF)

// frameLen validates that a frame body length fits a uint32 that is not the
// liveness sentinel: 0xFFFFFFFF is reserved on the wire, so a real frame can
// never use it. The comparison runs in int64/uint64 so it compiles on 32-bit.
func frameLen(n int) (uint32, error) {
	if n < 0 || int64(n) >= int64(livenessSentinel) {
		return 0, fmt.Errorf("frame length %d out of range", n)
	}
	return uint32(n), nil
}

// WriteSnapshot persists a projection snapshot: the reference sequence (events at
// or before it are reflected in the snapshot) and the synthetic events that
// reconstruct the live graph. On restart the snapshot is applied, then only events
// after seq are replayed — bounding restart time by snapshot age, not history (#45
// /#49). seq should be read BEFORE the graph is sampled, so the replayed tail
// overlaps rather than skips (re-applying a create/add is idempotent).
func (s *Store) WriteSnapshot(seq uint64, events []model.Event, liveness []byte) error {
	var buf bytes.Buffer
	buf.Write(encodeU64(seq))
	var lenbuf [4]byte
	for i := range events {
		b, err := proto.Marshal(events[i].ToProto())
		if err != nil {
			return fmt.Errorf("marshaling snapshot event %d: %w", i, err)
		}
		fl, err := frameLen(len(b))
		if err != nil {
			return fmt.Errorf("snapshot event %d: %w", i, err)
		}
		binary.BigEndian.PutUint32(lenbuf[:], fl)
		buf.Write(lenbuf[:])
		buf.Write(b)
	}
	if len(liveness) > 0 {
		fl, err := frameLen(len(liveness))
		if err != nil {
			return fmt.Errorf("snapshot liveness section: %w", err)
		}
		binary.BigEndian.PutUint32(lenbuf[:], livenessSentinel)
		buf.Write(lenbuf[:])
		binary.BigEndian.PutUint32(lenbuf[:], fl)
		buf.Write(lenbuf[:])
		buf.Write(liveness)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.Set(snapshotKey, buf.Bytes(), pebble.Sync); err != nil {
		return fmt.Errorf("writing snapshot: %w", err)
	}
	s.snapshotSeq = seq
	s.snapshotsWritten++
	return nil
}

// DropSnapshot removes the persisted projection snapshot, so the next start
// replays the full log. The recovery path for a corrupt snapshot: it discards
// the snapshot without touching the event log (the source of truth).
func (s *Store) DropSnapshot() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.db.Delete(snapshotKey, pebble.Sync); err != nil {
		return fmt.Errorf("dropping snapshot: %w", err)
	}
	s.snapshotSeq = 0
	return nil
}

// ReadSnapshot returns the stored snapshot's reference sequence and events. ok is
// false when no snapshot exists yet.
func (s *Store) ReadSnapshot() (seq uint64, events []model.Event, liveness []byte, ok bool, err error) {
	v, closer, gerr := s.db.Get(snapshotKey)
	if errors.Is(gerr, pebble.ErrNotFound) {
		return 0, nil, nil, false, nil
	}
	if gerr != nil {
		return 0, nil, nil, false, fmt.Errorf("reading snapshot: %w", gerr)
	}
	data := make([]byte, len(v))
	copy(data, v)
	_ = closer.Close()

	if len(data) < 8 {
		return 0, nil, nil, false, fmt.Errorf("snapshot too short: %d bytes", len(data))
	}
	seq = binary.BigEndian.Uint64(data[:8])
	rest := data[8:]
	for len(rest) > 0 {
		if len(rest) < 4 {
			return 0, nil, nil, false, errors.New("snapshot truncated (length prefix)")
		}
		n := binary.BigEndian.Uint32(rest[:4])
		rest = rest[4:]
		if n == livenessSentinel {
			// The liveness section: one length-delimited opaque blob, owned by
			// the change engine (#139). Pre-section snapshots never reach here.
			// A truncated section must not fail the read — the projection
			// events before it are intact, and the blob is only a liveness
			// hint the engine's sweep self-heals without. Returning whatever
			// bytes remain lets the engine's own decoder reject (and the
			// caller warn about) the partial blob, the same path as JSON-level
			// corruption.
			if len(rest) < 4 {
				liveness = rest
				rest = nil
				continue
			}
			ln := binary.BigEndian.Uint32(rest[:4])
			rest = rest[4:]
			if int64(len(rest)) < int64(ln) {
				liveness = rest
				rest = nil
				continue
			}
			liveness = rest[:ln]
			rest = rest[ln:]
			continue
		}
		if int64(len(rest)) < int64(n) {
			return 0, nil, nil, false, errors.New("snapshot truncated (event body)")
		}
		var pe toisev1.Event
		if uerr := proto.Unmarshal(rest[:n], &pe); uerr != nil {
			return 0, nil, nil, false, fmt.Errorf("decoding snapshot event: %w", uerr)
		}
		events = append(events, model.EventFromProto(&pe))
		rest = rest[n:]
	}
	return seq, events, liveness, true, nil
}

// ScanFrom visits events whose sequence is strictly greater than afterSeq, in
// append order. ScanFrom(0, fn) is equivalent to Scan. Used to replay the tail
// after applying a snapshot.
func (s *Store) ScanFrom(afterSeq uint64, fn func(seq uint64, ev model.Event) error) error {
	lower := primaryKey(afterSeq + 1)
	upper := prefixUpperBound([]byte(primaryPrefix))
	iter, err := s.db.NewIter(&pebble.IterOptions{LowerBound: lower, UpperBound: upper})
	if err != nil {
		return fmt.Errorf("opening tail iterator: %w", err)
	}
	defer func() { _ = iter.Close() }()
	for iter.First(); iter.Valid(); iter.Next() {
		seq := seqFromKeySuffix(iter.Key())
		var pe toisev1.Event
		if uerr := proto.Unmarshal(iter.Value(), &pe); uerr != nil {
			return fmt.Errorf("decoding seq %d: %w", seq, uerr)
		}
		if ferr := fn(seq, model.EventFromProto(&pe)); ferr != nil {
			return ferr
		}
	}
	return iter.Error()
}

// Checkpoint writes a consistent copy of the store into destDir (which must not
// exist) using Pebble's checkpoint — a live, lock-free snapshot suitable for
// backup. Restore by pointing --data-dir at a copy of destDir. (#49)
func (s *Store) Checkpoint(destDir string) error {
	if s.readOnly {
		// Pebble's Checkpoint cannot run on a read-only DB (it hard-links the
		// OPTIONS file a read-only open never writes). A read-only open holds
		// the exclusive directory lock and performs no flush, compaction, or
		// WAL write, so the store directory is frozen: a plain file copy is an
		// equally consistent backup.
		if err := s.copyDir(destDir); err != nil {
			return fmt.Errorf("checkpointing read-only store to %s: %w", destDir, err)
		}
		return nil
	}
	if err := s.db.Checkpoint(destDir); err != nil {
		return fmt.Errorf("checkpointing store to %s: %w", destDir, err)
	}
	return nil
}

// copyDir copies every regular file of the (frozen, read-only) store directory
// into destDir, which must not exist — the same contract as Pebble's
// Checkpoint. The LOCK file is skipped so the copy is openable while the
// source is still held.
func (s *Store) copyDir(destDir string) error {
	if _, err := os.Stat(destDir); err == nil {
		return fmt.Errorf("destination %s already exists", destDir)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking destination: %w", err)
	}
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return fmt.Errorf("creating destination: %w", err)
	}
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("listing store dir: %w", err)
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || e.Name() == "LOCK" {
			continue
		}
		if cerr := copyFileSync(filepath.Join(s.dir, e.Name()), filepath.Join(destDir, e.Name())); cerr != nil {
			return cerr
		}
	}
	d, err := os.Open(destDir) // #nosec G304 -- destDir is the operator-supplied snapshot destination, created above
	if err != nil {
		return fmt.Errorf("opening destination for sync: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("syncing destination: %w", err)
	}
	return nil
}

// copyFileSync copies src to dst and fsyncs the copy — a backup that vanishes
// on the next power cut is no backup.
func copyFileSync(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- src is a file listed from the store directory the operator configured
	if err != nil {
		return fmt.Errorf("opening %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- dst is inside the operator-supplied snapshot destination
	if err != nil {
		return fmt.Errorf("creating %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("copying %s: %w", src, err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("syncing %s: %w", dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", dst, err)
	}
	return nil
}

// SnapshotSeq and SnapshotsWritten back the snapshot metrics.
func (s *Store) SnapshotSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotSeq
}

func (s *Store) SnapshotsWritten() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotsWritten
}
