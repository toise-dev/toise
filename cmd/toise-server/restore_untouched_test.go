package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/logship"
	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/store"
)

func dirSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			snap[rel+"/"] = ""
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(b)
		snap[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

func hostEvent(id string) model.Event {
	when := time.Unix(1_700_000_000, 0).UTC()
	return model.Event{Entity: &model.EntityEvent{
		EventID: id, ChangeType: model.EntityCreated,
		Entity: model.Entity{Type: model.TypeHost,
			Identity: []model.KeyValue{{Key: "host.id", Value: model.StringValue(id)}}},
		EventTime: when, RecordedAt: when, SchemaVersion: model.SchemaVersion,
	}}
}

func shippedSource(t *testing.T, ids ...string) (segDir string, sink *logship.FileSink) {
	t.Helper()
	src, err := store.Open(filepath.Join(t.TempDir(), "acme"), store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	segDir = t.TempDir()
	sink = mustSink(t, segDir)
	sh := logship.New(sink)
	for _, id := range ids {
		if aerr := src.Append(hostEvent(id)); aerr != nil {
			t.Fatal(aerr)
		}
		if _, serr := sh.Ship(context.Background(), "acme", src); serr != nil {
			t.Fatal(serr)
		}
	}
	return segDir, sink
}

func TestRestoreRefusalWritesNothingToANonEmptyTarget(t *testing.T) {
	segDir, _ := shippedSource(t, "e1", "e2")

	dst := t.TempDir()
	existing, err := store.Open(filepath.Join(dst, "acme"), store.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if aerr := existing.Append(hostEvent("live1")); aerr != nil {
		t.Fatal(aerr)
	}
	if cerr := existing.Close(); cerr != nil {
		t.Fatal(cerr)
	}

	before := dirSnapshot(t, dst)
	if rerr := runRestoreLog([]string{"--from", segDir, "--data-dir", dst}, func(string) string { return "" }); rerr == nil {
		t.Fatal("restore into a store that already holds events must refuse")
	}
	after := dirSnapshot(t, dst)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a refused restore changed the target: %s", snapshotDiff(before, after))
	}
}

func TestFailedRestoreLeavesAPreExistingEmptyDirectoryAsItWas(t *testing.T) {
	segDir, sink := shippedSource(t, "e1", "e2", "e3")
	names, err := sink.List(context.Background(), "acme/")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if strings.HasPrefix(n, "acme/0000000000000000-") {
			if derr := sink.Delete(context.Background(), n); derr != nil {
				t.Fatal(derr)
			}
		}
	}

	dst := t.TempDir()
	if merr := os.MkdirAll(filepath.Join(dst, "acme"), 0o750); merr != nil {
		t.Fatal(merr)
	}
	before := dirSnapshot(t, dst)
	if rerr := runRestoreLog([]string{"--from", segDir, "--data-dir", dst}, func(string) string { return "" }); rerr == nil {
		t.Fatal("restore of a broken chain must error")
	}
	after := dirSnapshot(t, dst)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a failed restore left files in the pre-existing directory: %s", snapshotDiff(before, after))
	}
}

func snapshotDiff(before, after map[string]string) string {
	var out []string
	for k, v := range after {
		if bv, ok := before[k]; !ok {
			out = append(out, "added "+k)
		} else if bv != v {
			out = append(out, "modified "+k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out = append(out, "removed "+k)
		}
	}
	if len(out) > 8 {
		out = append(out[:8], "...")
	}
	return strings.Join(out, ", ")
}
