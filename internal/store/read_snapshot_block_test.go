package store

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

func TestLogReadsDoNotLoadTheSnapshotBlock(t *testing.T) {
	dir := t.TempDir()
	var s *Store
	t.Cleanup(func() {
		if s != nil {
			_ = s.Close()
		}
	})

	var err error
	s, err = Open(dir, DefaultConfig())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	const (
		eventCount  = 2000
		entityCount = 20
	)
	events := make([]model.Event, 0, eventCount)
	for i := 0; i < eventCount; i++ {
		id := model.EntityID(fmt.Sprintf("entity-%02d", i%entityCount))
		events = append(events, mkEntityEvent(id, model.EntityUnchanged, ts(int64(i))))
	}
	if err = s.Append(events...); err != nil {
		t.Fatalf("append events: %v", err)
	}
	if err = s.db.Flush(); err != nil {
		t.Fatalf("flush events: %v", err)
	}
	if err = s.db.Compact([]byte("a"), []byte("z"), false); err != nil {
		t.Fatalf("compact events: %v", err)
	}

	liveness := make([]byte, 12<<20)
	rng := rand.New(rand.NewSource(1))
	if _, err = rng.Read(liveness); err != nil {
		t.Fatalf("generate liveness blob: %v", err)
	}
	if err = s.WriteSnapshot(s.Sequence(), events, liveness); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	if err = s.db.Flush(); err != nil {
		t.Fatalf("flush snapshot: %v", err)
	}

	snapshotPath := ""
	levels, err := s.db.SSTables()
	if err != nil {
		t.Fatalf("list sstables: %v", err)
	}
	for _, level := range levels {
		for _, info := range level {
			if bytes.Equal(info.Smallest.UserKey, snapshotKey) && bytes.Equal(info.Largest.UserKey, snapshotKey) {
				snapshotPath = filepath.Join(dir, fmt.Sprintf("%06d.sst", info.FileNum))
			}
		}
	}
	if snapshotPath == "" {
		t.Fatal("no sstable contains only the snapshot key")
	}

	if err = s.Close(); err != nil {
		t.Fatalf("close store before corruption: %v", err)
	}
	s = nil
	s, err = Open(dir, DefaultConfig())
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}

	f, err := os.OpenFile(snapshotPath, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open snapshot table for corruption: %v", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		t.Fatalf("stat snapshot table: %v", err)
	}
	if info.Size() < 2<<20 {
		_ = f.Close()
		t.Fatalf("snapshot table is too small to corrupt: %d bytes", info.Size())
	}
	corruption := bytes.Repeat([]byte{0xff}, 1<<20)
	if _, err := f.WriteAt(corruption, info.Size()/2); err != nil {
		_ = f.Close()
		t.Fatalf("corrupt snapshot table: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close corrupted snapshot table: %v", err)
	}

	ctx := context.Background()
	t.Run("time range", func(t *testing.T) {
		count := 0
		err := s.ScanByTimeRange(ctx, ts(0), ts(2000), func(model.Event) error {
			count++
			return nil
		})
		if err != nil {
			t.Fatalf("scan time range: %v", err)
		}
		if count != eventCount {
			t.Fatalf("scanned %d events, want %d", count, eventCount)
		}
	})

	entityID := model.EntityID("entity-00")
	t.Run("by entity", func(t *testing.T) {
		events, err := s.ReadByEntity(ctx, entityID)
		if err != nil {
			t.Fatalf("read by entity: %v", err)
		}
		if len(events) != eventCount/entityCount {
			t.Fatalf("read %d entity events, want %d", len(events), eventCount/entityCount)
		}
	})

	t.Run("entity before", func(t *testing.T) {
		_, ok, err := s.EntityBefore(ctx, entityID, s.Sequence())
		if err != nil {
			t.Fatalf("read entity before: %v", err)
		}
		if !ok {
			t.Fatal("entity before returned no entity")
		}
	})

	t.Run("resolve", func(t *testing.T) {
		var seqs []uint64
		err := s.ScanTimeIndex(ctx, ts(0), ts(2000), false, func(entry TimeIndexEntry) error {
			if len(seqs) < 50 {
				seqs = append(seqs, entry.Seq)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan time index: %v", err)
		}
		if len(seqs) != 50 {
			t.Fatalf("collected %d sequences, want 50", len(seqs))
		}
		for _, seq := range seqs {
			_, ok, err := s.Resolve(seq)
			if err != nil {
				t.Fatalf("resolve seq %d: %v", seq, err)
			}
			if !ok {
				t.Fatalf("resolve seq %d returned no event", seq)
			}
		}
	})

	if _, _, _, _, err := s.ReadSnapshot(); err == nil {
		t.Fatal("ReadSnapshot succeeded despite snapshot table corruption")
	}
}
