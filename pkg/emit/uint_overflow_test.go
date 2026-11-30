package emit

import (
	"math"
	"strconv"
	"testing"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

func TestPutAnyValueUint(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip()
	}
	var maxInt64 uint64 = math.MaxInt64
	tests := []struct {
		name string
		v    uint
		want int64
		ok   bool
	}{
		{name: "small", v: 42, want: 42, ok: true},
		{name: "max int64", v: uint(maxInt64), want: math.MaxInt64, ok: true},
		{name: "max int64 plus one", v: uint(maxInt64 + 1), want: 0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dst := pcommon.NewValueEmpty()
			err := putAnyValue(dst, tt.v)
			if tt.ok {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got := dst.Int(); got != tt.want {
					t.Fatalf("got %d, want %d", got, tt.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error, got %d", dst.Int())
			}
		})
	}
}
