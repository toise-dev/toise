package logship

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

// Head is the marker the shipper writes after every segment. It records the
// last sequence the shipper wrote, so a restore can tell a chain that ends
// early from one that is complete. It lives under the shipping prefix, so
// each replica's prefix carries its own.
type Head struct {
	Seq       uint64    `json:"seq"`
	WrittenAt time.Time `json:"written_at"`
}

// headName is the sink key of the tenant's head marker.
func headName(tenant string) string {
	return tenant + "/head"
}

// discardHandler drops every record; it stands in for slog.DiscardHandler on
// Go versions that predate it.
type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardHandler{} }
func (discardHandler) WithGroup(string) slog.Handler             { return discardHandler{} }

// newDiscardLogger returns a logger that throws records away.
func newDiscardLogger() *slog.Logger {
	return slog.New(discardHandler{})
}

// SetLogger sets the logger the shipper uses for progress records. A nil
// logger restores a discarding one, the default.
func (sh *Shipper) SetLogger(l *slog.Logger) {
	if l == nil {
		l = newDiscardLogger()
	}
	sh.logger = l
}

// writeHead records seq as the last shipped sequence for tenant.
func (sh *Shipper) writeHead(ctx context.Context, tenant string, seq uint64) error {
	b, err := json.Marshal(Head{Seq: seq, WrittenAt: sh.now()})
	if err != nil {
		return fmt.Errorf("logship: encoding head marker of %s: %w", tenant, err)
	}
	if err := sh.sink.Put(ctx, headName(tenant), b); err != nil {
		return err
	}
	sh.mu.Lock()
	sh.headSeq[tenant] = seq
	sh.mu.Unlock()
	return nil
}

// ReadHead returns the tenant's head marker. A missing marker is reported as
// (Head{}, false, nil); a present but undecodable marker is an error.
func (sh *Shipper) ReadHead(ctx context.Context, tenant string) (Head, bool, error) {
	// The listing decides presence, the same way the segments are found, so a
	// read failure is never mistaken for an absent marker. Listing the key's
	// own prefix bounds the listing to the marker itself.
	names, err := sh.sink.List(ctx, headName(tenant))
	if err != nil {
		return Head{}, false, fmt.Errorf("logship: listing %s for its head marker: %w", tenant, err)
	}
	want := headName(tenant)
	present := false
	for _, n := range names {
		if n == want {
			present = true
			break
		}
	}
	if !present {
		return Head{}, false, nil
	}
	b, err := sh.sink.Get(ctx, want)
	if err != nil {
		return Head{}, false, fmt.Errorf("logship: reading head marker of %s: %w", tenant, err)
	}
	var h Head
	if err := json.Unmarshal(b, &h); err != nil {
		return Head{}, false, fmt.Errorf("logship: decoding head marker of %s: %w", tenant, err)
	}
	return h, true, nil
}

// ReplayReport describes the outcome of a checked replay.
type ReplayReport struct {
	// Horizon is the prune horizon carried by the base the replay started
	// from, or the zero time when it replayed from the start of the log.
	Horizon time.Time
	// HeadChecked reports whether a head marker was found and used to verify
	// that the chain is complete.
	HeadChecked bool
}

// ReplayChecked replays the tenant's shipped log and verifies, against the
// head marker, that the chain does not end early.
func (sh *Shipper) ReplayChecked(ctx context.Context, tenant string, apply func(model.Event) error) (ReplayReport, error) {
	return sh.replayChecked(ctx, tenant, apply)
}
