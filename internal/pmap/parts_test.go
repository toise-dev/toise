package pmap

import (
	"fmt"
	"testing"
)

type kv struct {
	k string
	v int
}

func collectRange(m Map[string, int]) []kv {
	var out []kv
	m.Range(func(k string, v int) bool {
		out = append(out, kv{k, v})
		return true
	})
	return out
}

func collectParts(m Map[string, int]) [][]kv {
	parts := make([][]kv, m.NumParts())
	for p := range parts {
		m.RangePart(p, func(k string, v int) bool {
			parts[p] = append(parts[p], kv{k, v})
			return true
		})
	}
	return parts
}

func checkParts(t *testing.T, m Map[string, int]) {
	t.Helper()
	want := collectRange(m)
	parts := collectParts(m)

	var got []kv
	for _, part := range parts {
		got = append(got, part...)
	}
	if len(got) != len(want) {
		t.Fatalf("concatenated parts have %d entries, Range has %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry %d: got %v, want %v", i, got[i], want[i])
		}
	}

	partOf := make(map[string]int, len(want))
	for p, part := range parts {
		for _, e := range part {
			if prev, dup := partOf[e.k]; dup {
				t.Fatalf("key %q appears in parts %d and %d", e.k, prev, p)
			}
			partOf[e.k] = p
		}
	}
	for _, e := range want {
		if p := m.PartOf(e.k); p != partOf[e.k] {
			t.Fatalf("PartOf(%q) = %d, but key lives in part %d", e.k, p, partOf[e.k])
		}
	}
}

func TestPartsMatchRange(t *testing.T) {
	for _, size := range []int{0, 1, 5, 40, 1000, 20000} {
		var m Map[string, int]
		for i := 0; i < size; i++ {
			m = m.Set(fmt.Sprintf("k%d", i), i)
		}
		m = m.Freeze()
		checkParts(t, m)
	}
}

func TestPartsCollisionRoot(t *testing.T) {
	m := newWithHash[string, int](func(string) uint64 { return 42 })
	const size = 100
	for i := 0; i < size; i++ {
		m = m.Set(fmt.Sprintf("k%d", i), i)
	}
	m = m.Freeze()

	// Equal hashes descend the trie to one collision node below the root,
	// so every entry must come out of a single part.
	checkParts(t, m)
	p := m.PartOf("k0")
	for i := 0; i < size; i++ {
		if got := m.PartOf(fmt.Sprintf("k%d", i)); got != p {
			t.Fatalf("PartOf(k%d) = %d, want %d like every colliding key", i, got, p)
		}
	}
}

func TestPartsEmpty(t *testing.T) {
	var m Map[string, int]
	if got := m.NumParts(); got != 0 {
		t.Fatalf("NumParts() = %d, want 0", got)
	}
	if got := m.PartOf("x"); got != 0 {
		t.Fatalf("PartOf(%q) = %d, want 0", "x", got)
	}
	m.RangePart(0, func(k string, v int) bool {
		t.Fatalf("RangePart(0, ...) called with %q on empty map", k)
		return false
	})
}

func TestRangePartStopsOnFalse(t *testing.T) {
	m := newWithHash[string, int](func(string) uint64 { return 7 })
	for i := 0; i < 10; i++ {
		m = m.Set(fmt.Sprintf("k%d", i), i)
	}
	m = m.Freeze()

	calls := 0
	m.RangePart(m.PartOf("k0"), func(k string, v int) bool {
		calls++
		return calls < 4
	})
	if calls != 4 {
		t.Fatalf("fn called %d times, want 4", calls)
	}
}
