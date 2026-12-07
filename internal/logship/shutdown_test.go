package logship

import (
	"context"
	"slices"
	"testing"

	"github.com/toise-dev/toise/internal/model"
)

// cancelSink simulates a Put interrupted by shutdown. In "lost" mode the
// segment never reaches the store; in "landed" mode it is fully written before
// the error is returned — the ambiguous outcome the shipper must tolerate.
type cancelSink struct {
	Sink
	armed bool
	mode  string
}

func (c *cancelSink) Put(ctx context.Context, name string, data []byte) error {
	if c.armed {
		if c.mode == "landed" {
			if err := c.Sink.Put(ctx, name, data); err != nil {
				return err
			}
		}
		return context.Canceled
	}
	return c.Sink.Put(ctx, name, data)
}

func TestShipInterruptedThenResumed(t *testing.T) {
	for _, mode := range []string{"lost", "landed"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			inner, err := NewFileSink(dir)
			if err != nil {
				t.Fatal(err)
			}
			sink := &cancelSink{Sink: inner, mode: mode}

			src := &fakeSource{events: []model.Event{ev("a"), ev("b")}}

			a := New(sink)
			n, err := a.Ship(context.Background(), "acme", src)
			if err != nil {
				t.Fatalf("initial ship: %v", err)
			}
			if n != 2 {
				t.Fatalf("initial ship n = %d, want 2", n)
			}

			src.events = append(src.events, ev("c"), ev("d"))
			sink.armed = true
			if _, shipErr := a.Ship(context.Background(), "acme", src); shipErr == nil {
				t.Fatal("armed ship succeeded, want error")
			}
			sink.armed = false

			b := New(sink)
			n, err = b.Ship(context.Background(), "acme", src)
			if err != nil {
				t.Fatalf("resumed ship: %v", err)
			}
			wantN := 2
			if mode == "landed" {
				wantN = 0
			}
			if n != wantN {
				t.Fatalf("resumed ship n = %d, want %d", n, wantN)
			}

			src.events = append(src.events, ev("e"))
			if n, shipErr := b.Ship(context.Background(), "acme", src); shipErr != nil || n != 1 {
				t.Fatalf("ship after resume: n = %d, err = %v, want 1, nil", n, shipErr)
			}

			c := New(sink)
			var got []string
			err = c.Replay(context.Background(), "acme", func(e model.Event) error {
				got = append(got, e.Entity.EventID)
				return nil
			})
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if want := []string{"a", "b", "c", "d", "e"}; !slices.Equal(got, want) {
				t.Fatalf("replayed ids = %v, want %v", got, want)
			}
		})
	}
}
