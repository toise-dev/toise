package change

import (
	"log/slog"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
	"github.com/toise-dev/toise/internal/projection"
)

func TestFloorDeadlineTable(t *testing.T) {
	tests := []struct {
		name     string
		deadline time.Time
		interval time.Duration
		now      time.Time
		want     time.Time
	}{
		{
			name:     "zero deadline",
			deadline: time.Time{},
			interval: time.Hour,
			now:      t0,
			want:     time.Time{},
		},
		{
			name:     "zero interval",
			deadline: t0.Add(-time.Second),
			interval: 0,
			now:      t0,
			want:     t0.Add(-time.Second),
		},
		{
			name:     "distant future deadline kept",
			deadline: t0.Add(2 * time.Hour),
			interval: 24 * time.Hour,
			now:      t0,
			want:     t0.Add(2 * time.Hour),
		},
		{
			name:     "future deadline beyond grace kept",
			deadline: t0.Add(10 * time.Minute),
			interval: 24 * time.Hour,
			now:      t0,
			want:     t0.Add(10 * time.Minute),
		},
		{
			name:     "future deadline within grace floored",
			deadline: t0.Add(time.Minute),
			interval: 24 * time.Hour,
			now:      t0,
			want:     t0.Add(5 * time.Minute),
		},
		{
			name:     "future deadline within interval floored",
			deadline: t0.Add(5 * time.Second),
			interval: 90 * time.Second,
			now:      t0,
			want:     t0.Add(90 * time.Second),
		},
		{
			name:     "future deadline within short interval floored",
			deadline: t0.Add(5 * time.Second),
			interval: 30 * time.Second,
			now:      t0,
			want:     t0.Add(30 * time.Second),
		},
		{
			name:     "deadline equal to now floored",
			deadline: t0,
			interval: 24 * time.Hour,
			now:      t0,
			want:     t0.Add(5 * time.Minute),
		},
		{
			name:     "past deadline uses minute interval",
			deadline: t0.Add(-time.Second),
			interval: time.Minute,
			now:      t0,
			want:     t0.Add(time.Minute),
		},
		{
			name:     "past deadline uses daily interval",
			deadline: t0.Add(-72 * time.Hour),
			interval: 24 * time.Hour,
			now:      t0,
			want:     t0.Add(24 * time.Hour),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := floorDeadline(tt.deadline, tt.interval, tt.now)
			if !got.Equal(tt.want) {
				t.Errorf("floorDeadline() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRestoreBoundsFutureDeadlineExtension(t *testing.T) {
	g := projection.New()
	now := t0
	e := New(g, &fakeAppender{}, WithClock(func() time.Time { return now }))
	_, err := e.ObserveEntity(EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "doomed")},
		Interval: 24 * time.Hour, Producer: "p1", EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity() error = %v", err)
	}
	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob() error = %v", err)
	}

	g2 := projection.New()
	for _, ev := range g.SnapshotEvents(t0) {
		g2.Apply(ev)
	}
	boot := t0.Add(24*time.Hour - 46*time.Second)
	now = boot
	e2 := New(g2, &fakeAppender{}, WithClock(func() time.Time { return now }),
		WithLogger(slog.New(slog.DiscardHandler)))
	if err = e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness() error = %v", err)
	}

	now = boot.Add(5*time.Minute - time.Second)
	n, err := e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 0 {
		t.Errorf("Sweep() before floored deadline expired %d references, want 0", got)
	}
	if got := g2.EntityCount(); got != 1 {
		t.Errorf("EntityCount() before floored deadline = %d, want 1", got)
	}

	now = t0.Add(24*time.Hour + 5*time.Minute + time.Second)
	n, err = e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 1 {
		t.Errorf("Sweep() after floored deadline expired %d references, want 1", got)
	}
	if got := g2.EntityCount(); got != 0 {
		t.Errorf("EntityCount() after floored deadline = %d, want 0", got)
	}
}

func TestRestoreFloorsDeadlineWithinInterval(t *testing.T) {
	g := projection.New()
	now := t0
	e := New(g, &fakeAppender{}, WithClock(func() time.Time { return now }))
	_, err := e.ObserveEntity(EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "doomed")},
		Interval: 90 * time.Second, Producer: "p1", EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity() error = %v", err)
	}
	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob() error = %v", err)
	}

	g2 := projection.New()
	for _, ev := range g.SnapshotEvents(t0) {
		g2.Apply(ev)
	}
	boot := t0.Add(85 * time.Second)
	now = boot
	e2 := New(g2, &fakeAppender{}, WithClock(func() time.Time { return now }),
		WithLogger(slog.New(slog.DiscardHandler)))
	if err = e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness() error = %v", err)
	}

	now = boot.Add(89 * time.Second)
	n, err := e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 0 {
		t.Errorf("Sweep() at boot+89s expired %d references, want 0", got)
	}
	if got := g2.EntityCount(); got != 1 {
		t.Errorf("EntityCount() at boot+89s = %d, want 1", got)
	}

	now = boot.Add(91 * time.Second)
	n, err = e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 1 {
		t.Errorf("Sweep() at boot+91s expired %d references, want 1", got)
	}
	if got := g2.EntityCount(); got != 0 {
		t.Errorf("EntityCount() at boot+91s = %d, want 0", got)
	}
}

func TestTwoRestartsBoundDeadlineExtension(t *testing.T) {
	g := projection.New()
	now := t0
	e := New(g, &fakeAppender{}, WithClock(func() time.Time { return now }))
	_, err := e.ObserveEntity(EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "doomed")},
		Interval: 24 * time.Hour, Producer: "p1", EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity() error = %v", err)
	}
	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob() error = %v", err)
	}

	g2 := projection.New()
	for _, ev := range g.SnapshotEvents(t0) {
		g2.Apply(ev)
	}
	firstBoot := t0.Add(24*time.Hour - 46*time.Second)
	now = firstBoot
	e2 := New(g2, &fakeAppender{}, WithClock(func() time.Time { return now }),
		WithLogger(slog.New(slog.DiscardHandler)))
	if err = e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("first RestoreLiveness() error = %v", err)
	}
	blob2, err := e2.LivenessBlob()
	if err != nil {
		t.Fatalf("second LivenessBlob() error = %v", err)
	}

	g3 := projection.New()
	for _, ev := range g2.SnapshotEvents(now) {
		g3.Apply(ev)
	}
	secondBoot := firstBoot.Add(time.Minute)
	now = secondBoot
	e3 := New(g3, &fakeAppender{}, WithClock(func() time.Time { return now }),
		WithLogger(slog.New(slog.DiscardHandler)))
	if err = e3.RestoreLiveness(blob2); err != nil {
		t.Fatalf("second RestoreLiveness() error = %v", err)
	}

	now = secondBoot.Add(5*time.Minute - time.Second)
	n, err := e3.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 0 {
		t.Errorf("Sweep() before second floored deadline expired %d references, want 0", got)
	}
	if got := g3.EntityCount(); got != 1 {
		t.Errorf("EntityCount() before second floored deadline = %d, want 1", got)
	}

	now = t0.Add(24*time.Hour + 10*time.Minute + time.Second)
	n, err = e3.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 1 {
		t.Errorf("Sweep() after two grace periods expired %d references, want 1", got)
	}
	if got := g3.EntityCount(); got != 0 {
		t.Errorf("EntityCount() = %d, want 0", got)
	}
}

func TestRestoreFloorsDeadlineLapsedDuringDowntime(t *testing.T) {
	g := projection.New()
	now := t0
	e := New(g, &fakeAppender{}, WithClock(func() time.Time { return now }))
	_, err := e.ObserveEntity(EntityObservation{
		Type:     model.TypeHost,
		Identity: []model.KeyValue{kv("host.id", "doomed")},
		Interval: 30 * time.Second, Producer: "p1", EventTime: t0,
	})
	if err != nil {
		t.Fatalf("ObserveEntity() error = %v", err)
	}
	blob, err := e.LivenessBlob()
	if err != nil {
		t.Fatalf("LivenessBlob() error = %v", err)
	}

	g2 := projection.New()
	for _, ev := range g.SnapshotEvents(t0) {
		g2.Apply(ev)
	}
	boot := t0.Add(5 * time.Minute)
	now = boot
	e2 := New(g2, &fakeAppender{}, WithClock(func() time.Time { return now }),
		WithLogger(slog.New(slog.DiscardHandler)))
	if err = e2.RestoreLiveness(blob); err != nil {
		t.Fatalf("RestoreLiveness() error = %v", err)
	}

	now = boot.Add(time.Second)
	n, err := e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 0 {
		t.Errorf("Sweep() at boot+1s expired %d references, want 0", got)
	}
	if got := g2.EntityCount(); got != 1 {
		t.Errorf("EntityCount() at boot+1s = %d, want 1", got)
	}

	now = boot.Add(31 * time.Second)
	n, err = e2.Sweep()
	if err != nil {
		t.Fatalf("Sweep() error = %v", err)
	}
	if got := n.Total(); got != 1 {
		t.Errorf("Sweep() at boot+31s expired %d references, want 1", got)
	}
	if got := g2.EntityCount(); got != 0 {
		t.Errorf("EntityCount() at boot+31s = %d, want 0", got)
	}
}
