package logship

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

type afterCall struct {
	prefix     string
	startAfter string
}

// cursorCountingSink records every List and ListAfter call, delegating everything
// to the embedded FileSink.
type cursorCountingSink struct {
	*FileSink
	lists  []string
	afters []afterCall
}

func (c *cursorCountingSink) List(ctx context.Context, prefix string) ([]string, error) {
	c.lists = append(c.lists, prefix)
	return c.FileSink.List(ctx, prefix)
}

func (c *cursorCountingSink) ListAfter(ctx context.Context, prefix, startAfter string) ([]string, error) {
	c.afters = append(c.afters, afterCall{prefix: prefix, startAfter: startAfter})
	return c.FileSink.ListAfter(ctx, prefix, startAfter)
}

// headFailSink fails Puts of the head marker while armed, simulating a segment
// that lands but whose head write fails.
type headFailSink struct {
	*FileSink
	armed bool
}

func (h *headFailSink) Put(ctx context.Context, name string, data []byte) error {
	if h.armed && name == headName("acme") {
		return errors.New("injected head write failure")
	}
	return h.FileSink.Put(ctx, name, data)
}

// noHeadSink never accepts the head marker, so no head exists at all.
type noHeadSink struct{ *FileSink }

func (h *noHeadSink) Put(ctx context.Context, name string, data []byte) error {
	if name == headName("acme") {
		return errors.New("head writes disabled")
	}
	return h.FileSink.Put(ctx, name, data)
}

// noAfterSink hides the embedded sink's AfterLister implementation.
type noAfterSink struct{ Sink }

func TestFirstShipDoesNotListWholePrefix(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}

	a := New(fs)
	src := &fakeSource{}
	for range 40 {
		src.events = append(src.events, ev(fmt.Sprintf("e%d", len(src.events)+1)))
		if _, err = a.Ship(context.Background(), "acme", src); err != nil {
			t.Fatal(err)
		}
	}

	cs := &cursorCountingSink{FileSink: fs}
	b := New(cs)
	src.events = append(src.events, ev("e41"))
	n, err := b.Ship(context.Background(), "acme", src)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("shipped %d events, want 1", n)
	}
	for _, p := range cs.lists {
		if p == "acme/" {
			t.Fatalf("full-prefix List of %q recorded; lists: %v", p, cs.lists)
		}
	}
	if len(cs.afters) != 1 {
		t.Fatalf("got %d ListAfter calls, want 1: %+v", len(cs.afters), cs.afters)
	}
	wantAfter := fmt.Sprintf("acme/%016x", uint64(40))
	if cs.afters[0].prefix != "acme/" || cs.afters[0].startAfter != wantAfter {
		t.Fatalf("ListAfter = %+v, want prefix acme/ startAfter %s", cs.afters[0], wantAfter)
	}
}

func TestCursorPicksSegmentPastHead(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	hs := &headFailSink{FileSink: fs}
	a := New(hs)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b")}}
	if _, err = a.Ship(context.Background(), "acme", src); err != nil {
		t.Fatal(err)
	}

	hs.armed = true
	src.events = append(src.events, ev("c"))
	n, err := a.Ship(context.Background(), "acme", src)
	if err == nil {
		t.Fatal("expected the head write error to be reported")
	}
	if n != 1 {
		t.Fatalf("shipped %d events, want 1", n)
	}
	if names, lerr := fs.List(context.Background(), "acme/"); lerr != nil {
		t.Fatal(lerr)
	} else if len(names) != 3 { // head + two segments
		t.Fatalf("objects = %v, want the head and two segments", names)
	}
	hs.armed = false

	cs := &cursorCountingSink{FileSink: fs}
	b := New(cs)
	src.events = append(src.events, ev("d"))
	n, err = b.Ship(context.Background(), "acme", src)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("shipped %d events, want 1 (only d)", n)
	}
	// The full derivation would also count c; only the bounded path proves the
	// segment past the head marker is found from the marker.
	for _, p := range cs.lists {
		if p != headName("acme") {
			t.Fatalf("List of %q recorded; only the head marker's own key may be listed: %v", p, cs.lists)
		}
	}
	// c's head write failed, so the marker still names b, sequence 2.
	want := afterCall{prefix: "acme/", startAfter: fmt.Sprintf("acme/%016x", uint64(2))}
	if len(cs.afters) != 1 || cs.afters[0] != want {
		t.Fatalf("ListAfter calls = %+v, want exactly %+v", cs.afters, want)
	}

	c := New(fs)
	var got []model.Event
	if err := c.Replay(context.Background(), "acme", func(e model.Event) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "c", "d"}; fmt.Sprint(ids(got)) != fmt.Sprint(want) {
		t.Fatalf("replayed %v, want %v", ids(got), want)
	}
}

func TestCursorWithoutHeadFallsBack(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	ns := &noHeadSink{FileSink: fs}
	a := New(ns)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, err = a.Ship(context.Background(), "acme", src); err == nil {
		t.Fatal("expected the head write error to be reported")
	}

	b := New(ns)
	src.events = append(src.events, ev("d"), ev("e"))
	n, err := b.Ship(context.Background(), "acme", src)
	if err == nil {
		t.Fatal("expected the head write error to be reported")
	}
	if n != 2 {
		t.Fatalf("shipped %d events, want 2", n)
	}

	c := New(fs)
	var got []model.Event
	if err := c.Replay(context.Background(), "acme", func(e model.Event) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "c", "d", "e"}; fmt.Sprint(ids(got)) != fmt.Sprint(want) {
		t.Fatalf("replayed %v, want %v", ids(got), want)
	}
}

func TestCursorWithoutAfterLister(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileSink(dir)
	if err != nil {
		t.Fatal(err)
	}
	plain := &noAfterSink{Sink: fs}
	a := New(plain)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b")}}
	if _, err = a.Ship(context.Background(), "acme", src); err != nil {
		t.Fatal(err)
	}

	b := New(plain)
	src.events = append(src.events, ev("c"))
	n, err := b.Ship(context.Background(), "acme", src)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("shipped %d events, want 1", n)
	}

	c := New(fs)
	var got []model.Event
	if err := c.Replay(context.Background(), "acme", func(e model.Event) error {
		got = append(got, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b", "c"}; fmt.Sprint(ids(got)) != fmt.Sprint(want) {
		t.Fatalf("replayed %v, want %v", ids(got), want)
	}
}
