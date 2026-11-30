package store

import (
	"strconv"
	"testing"
)

func TestFrameLen(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip()
	}
	const max = int(livenessSentinel)
	tests := []struct {
		name string
		n    int
		want uint32
		ok   bool
	}{
		{name: "zero", n: 0, want: 0, ok: true},
		{name: "max minus one", n: max - 1, want: uint32(max - 1), ok: true},
		{name: "max", n: max, want: 0, ok: false},
		{name: "max plus one", n: max + 1, want: 0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := frameLen(tt.n)
			if tt.ok {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got != tt.want {
					t.Fatalf("got %d, want %d", got, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error, got %d", got)
			}
		})
	}
}

func TestFrameLenNegative(t *testing.T) {
	if _, err := frameLen(-1); err == nil {
		t.Fatal("expected error for negative length")
	}
}
