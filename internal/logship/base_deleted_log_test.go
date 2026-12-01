package logship

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/toise-dev/toise/internal/model"
)

func TestCompactLogsWhenItDeletesABase(t *testing.T) {
	tl := newTimeline(t, nil)
	cl := &captureLogger{}
	tl.sh.SetLogger(cl.logger())
	for _, h := range []time.Duration{0, 13 * time.Hour, 26 * time.Hour} {
		if err := tl.step(h); err != nil {
			t.Fatalf("step %v: %v", h, err)
		}
	}
	if cl.has("log shipping base deleted") {
		t.Fatal("a base was reported deleted before any was")
	}
	if err := tl.step(40 * time.Hour); err != nil {
		t.Fatalf("step 40h: %v", err)
	}
	if !cl.has("log shipping base deleted") {
		t.Errorf("no \"log shipping base deleted\" line; messages: %v", cl.messages)
	}
}

func TestReplayErrorNamesTheMissingRangeInSegmentNameHex(t *testing.T) {
	sink, err := NewFileSink(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sh := New(sink)
	src := &fakeSource{events: []model.Event{ev("a"), ev("b"), ev("c")}}
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	src.events = append(src.events, ev("d"), ev("e"), ev("f"), ev("g"), ev("h"), ev("i"), ev("j"), ev("k"), ev("l"), ev("m"), ev("n"), ev("o"), ev("p"), ev("q"))
	if _, ierr := sh.Ship(context.Background(), "acme", src); ierr != nil {
		t.Fatal(ierr)
	}
	if ierr := sink.Delete(context.Background(), segmentName("acme", 3, 17)); ierr != nil {
		t.Fatal(ierr)
	}
	_, err = sh.ReplayChecked(context.Background(), "acme", func(model.Event) error { return nil })
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "(0000000000000003, 0000000000000011]") {
		t.Errorf("error %q, want the missing range in zero-padded hex like segment names", err.Error())
	}
}
