// Package logship ships immutable event-log segments off-node on a cadence —
// the continuous, finer-RPO complement to the cold checkpoint backup (ADR 0029).
// A tenant's log is exported as contiguous segments keyed by sequence range; the
// shipper derives its cursor from the sink itself, so it is stateless and
// crash-safe. The Sink abstraction keeps any object-store SDK out of the core
// build (ADR 0030): the filesystem sink here serves NFS / a mounted bucket /
// rsync targets, and an S3-class Sink is a drop-in.
package logship

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Sink is a content-addressable store for immutable segment objects. Names are
// forward-slash paths (e.g. "acme/0000...-0000....seg"); a backend maps them to
// its own layout. Put must be atomic (no torn object is ever observable).
type Sink interface {
	Put(ctx context.Context, name string, data []byte) error
	Get(ctx context.Context, name string) ([]byte, error)
	// GetPrefix returns at most the first n bytes of the object (fewer if the
	// object is shorter). Backends with ranged reads use it so callers can
	// inspect a header without fetching the whole object.
	GetPrefix(ctx context.Context, name string, n int) ([]byte, error)
	// List returns the names under prefix, in lexical order.
	List(ctx context.Context, prefix string) ([]string, error)
	// Delete removes name; a missing object is not an error.
	Delete(ctx context.Context, name string) error
}

// AfterLister is an optional Sink extension: names under prefix that sort
// strictly after startAfter, in lexical order. Backends with server-side
// start-after listing implement it so a caller resuming from a known key does
// not page through everything before it.
type AfterLister interface {
	ListAfter(ctx context.Context, prefix, startAfter string) ([]string, error)
}

// FileSink is a Sink backed by a local directory tree. Point it at a mounted
// object-store bucket, an NFS export, or an rsync staging dir. It has no
// external dependency, so it ships in the core build (ADR 0030).
type FileSink struct{ root string }

// NewFileSink roots a FileSink at dir, creating it if absent.
func NewFileSink(dir string) (*FileSink, error) {
	if dir == "" {
		return nil, fmt.Errorf("logship: empty sink directory")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("logship: creating sink dir %s: %w", dir, err)
	}
	return &FileSink{root: dir}, nil
}

func (f *FileSink) path(name string) string {
	return filepath.Join(f.root, filepath.FromSlash(name))
}

// Put writes name atomically: a temp file in the destination directory, fsynced,
// then renamed — so a reader never sees a partial segment and a crash leaves no
// half-written object behind.
func (f *FileSink) Put(ctx context.Context, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst := f.path(name)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("logship: mkdir for %s: %w", name, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".seg-*")
	if err != nil {
		return fmt.Errorf("logship: temp for %s: %w", name, err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op once renamed
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("logship: write %s: %w", name, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("logship: sync %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("logship: close %s: %w", name, err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return fmt.Errorf("logship: publish %s: %w", name, err)
	}
	return nil
}

// Get reads an object previously written by Put.
func (f *FileSink) Get(ctx context.Context, name string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(f.path(name))
	if err != nil {
		return nil, fmt.Errorf("logship: reading %s: %w", name, err)
	}
	return data, nil
}

// GetPrefix reads up to n bytes from the start of the object; a file shorter
// than n yields its full content.
func (f *FileSink) GetPrefix(ctx context.Context, name string, n int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if n <= 0 {
		return nil, nil
	}
	file, err := os.Open(f.path(name))
	if err != nil {
		return nil, fmt.Errorf("logship: reading %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	buf := make([]byte, n)
	m, err := io.ReadFull(file, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, fmt.Errorf("logship: reading %s: %w", name, err)
	}
	return buf[:m], nil
}

// List returns segment names under prefix in lexical order, skipping the
// in-flight temp files Put leaves until rename.
func (f *FileSink) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var names []string
	walkRoot := f.root
	err := filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(walkRoot, p)
		if rerr != nil {
			return rerr
		}
		name := filepath.ToSlash(rel)
		if strings.HasPrefix(filepath.Base(name), ".seg-") {
			return nil // an in-flight temp file
		}
		if strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("logship: listing %q: %w", prefix, err)
	}
	sort.Strings(names)
	return names, nil
}

// ListAfter returns the names under prefix that sort strictly after
// startAfter, in lexical order, by filtering the full listing.
func (f *FileSink) ListAfter(ctx context.Context, prefix, startAfter string) ([]string, error) {
	names, err := f.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		if n > startAfter {
			out = append(out, n)
		}
	}
	return out, nil
}

// Delete removes the object name; a missing object is not an error.
func (f *FileSink) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(f.path(name)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("logship: delete %s: %w", name, err)
	}
	return nil
}
