package pmap

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

func checkContents(t *testing.T, m Map[string, int], model map[string]int, context string) {
	t.Helper()
	if m.Len() != len(model) {
		t.Fatalf("%s: Len = %d, want %d", context, m.Len(), len(model))
	}
	seen := make(map[string]int, len(model))
	m.Range(func(k string, v int) bool {
		mv, ok := model[k]
		if !ok {
			t.Fatalf("%s: Range yielded unexpected key %q", context, k)
		}
		if mv != v {
			t.Fatalf("%s: key %q: Range value %d, want %d", context, k, v, mv)
		}
		if _, dup := seen[k]; dup {
			t.Fatalf("%s: Range yielded duplicate key %q", context, k)
		}
		seen[k] = v
		return true
	})
	if len(seen) != len(model) {
		t.Fatalf("%s: Range visited %d keys, want %d", context, len(seen), len(model))
	}
}

func runModel(t *testing.T, m Map[string, int], keys []string, ops int, rng *rand.Rand, context string) {
	t.Helper()
	model := make(map[string]int)
	for i := 0; i < ops; i++ {
		k := keys[rng.IntN(len(keys))]
		switch op := rng.IntN(10); {
		case op < 6:
			v := rng.IntN(1_000_000)
			m = m.Set(k, v)
			model[k] = v
		case op < 9:
			m = m.Delete(k)
			delete(model, k)
		default:
			v, ok := m.Get(k)
			mv, mok := model[k]
			if ok != mok {
				t.Fatalf("%s: op %d: Get(%q) ok = %v, want %v", context, i, k, ok, mok)
			}
			if ok && v != mv {
				t.Fatalf("%s: op %d: Get(%q) = %d, want %d", context, i, k, v, mv)
			}
		}
		if m.Len() != len(model) {
			t.Fatalf("%s: op %d: Len = %d, want %d", context, i, m.Len(), len(model))
		}
	}
	checkContents(t, m, model, context)
}

func TestModelRandom(t *testing.T) {
	for _, s := range []uint64{1, 2, 3, 42} {
		keys := make([]string, 5000)
		for i := range keys {
			keys[i] = fmt.Sprintf("key-%d", i)
		}
		rng := rand.New(rand.NewPCG(s, s+1))
		var m Map[string, int]
		runModel(t, m, keys, 200_000, rng, fmt.Sprintf("TestModelRandom(seed=%d)", s))
	}
}

func TestModelCollisions(t *testing.T) {
	for _, s := range []uint64{7, 8} {
		keys := make([]string, 500)
		for i := range keys {
			keys[i] = fmt.Sprintf("k%d", i)
		}
		// Only 4 distinct hash values: forces collision nodes and deep paths.
		m := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) })
		rng := rand.New(rand.NewPCG(s, s+1))
		runModel(t, m, keys, 50_000, rng, fmt.Sprintf("TestModelCollisions(seed=%d)", s))
	}
}

func TestMutableModel(t *testing.T) {
	for _, s := range []uint64{1, 2, 3, 42} {
		keys := make([]string, 5000)
		for i := range keys {
			keys[i] = fmt.Sprintf("key-%d", i)
		}
		rng := rand.New(rand.NewPCG(s, s+1))
		m := Map[string, int]{}.Mutable()
		runModel(t, m, keys, 200_000, rng, fmt.Sprintf("TestMutableModel(seed=%d)", s))
	}
	for _, s := range []uint64{7, 8} {
		keys := make([]string, 500)
		for i := range keys {
			keys[i] = fmt.Sprintf("k%d", i)
		}
		// Only 4 distinct hash values: forces collision nodes and deep paths.
		m := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) }).Mutable()
		rng := rand.New(rand.NewPCG(s, s+1))
		runModel(t, m, keys, 200_000, rng, fmt.Sprintf("TestMutableModel/collisions(seed=%d)", s))
	}
}

func assertFrozen(t *testing.T, f Map[string, int], want map[string]int, context string) {
	t.Helper()
	if f.Len() != len(want) {
		t.Fatalf("%s: Len = %d, want %d", context, f.Len(), len(want))
	}
	for k, v := range want {
		got, ok := f.Get(k)
		if !ok || got != v {
			t.Fatalf("%s: Get(%q) = %d, %v; want %d, true", context, k, got, ok, v)
		}
	}
	checkContents(t, f, want, context)
}

func runFreezeIsolation(t *testing.T, base Map[string, int], context string) {
	t.Helper()
	rng := rand.New(rand.NewPCG(99, 100))
	keys := make([]string, 200)
	for i := range keys {
		keys[i] = fmt.Sprintf("fi-%d", i)
	}

	m := base.Mutable()
	for i := 0; i < 2000; i++ {
		m = m.Set(keys[rng.IntN(len(keys))], rng.IntN(1_000_000))
	}

	type frozenVersion struct {
		m    Map[string, int]
		want map[string]int
	}
	var frozens []frozenVersion

	for cycle := 0; cycle < 20; cycle++ {
		f := m.Freeze()
		want := make(map[string]int)
		f.Range(func(k string, v int) bool {
			want[k] = v
			return true
		})
		frozens = append(frozens, frozenVersion{m: f, want: want})

		w := f.Mutable()
		for i := 0; i < 5000; i++ {
			k := keys[rng.IntN(len(keys))]
			if rng.IntN(10) < 7 {
				w = w.Set(k, rng.IntN(1_000_000))
			} else {
				w = w.Delete(k)
			}
		}
		// The frozen version must already be untouched after the writes.
		assertFrozen(t, f, want, fmt.Sprintf("%s cycle %d (immediate)", context, cycle))
		m = w
	}

	// All frozen versions must still be intact at the end.
	for i, fv := range frozens {
		assertFrozen(t, fv.m, fv.want, fmt.Sprintf("%s cycle %d (final)", context, i))
	}
}

func TestFreezeIsolation(t *testing.T) {
	var zero Map[string, int]
	runFreezeIsolation(t, zero, "TestFreezeIsolation")

	colliding := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) })
	runFreezeIsolation(t, colliding, "TestFreezeIsolation/collisions")
}

func TestMutableReusesNodes(t *testing.T) {
	m := Map[string, int]{}.Mutable()
	for i := 0; i < 100_000; i++ {
		m = m.Set(fmt.Sprintf("k%d", i), i)
	}
	k := "k42424"
	allocs := testing.AllocsPerRun(100, func() {
		m = m.Set(k, 7)
	})
	if allocs > 2 {
		t.Fatalf("AllocsPerRun for in-place value replacement = %v, want <= 2", allocs)
	}
	if v, ok := m.Get(k); !ok || v != 7 {
		t.Fatalf("Get(%q) = %d, %v; want 7, true", k, v, ok)
	}
	if m.Len() != 100_000 {
		t.Fatalf("Len = %d, want 100000", m.Len())
	}
}

func TestPersistence(t *testing.T) {
	var m1 Map[string, int]
	original := make(map[string]int, 1000)
	for i := 0; i < 1000; i++ {
		k := fmt.Sprintf("orig-%d", i)
		m1 = m1.Set(k, i)
		original[k] = i
	}

	m2 := m1
	for i := 0; i < 500; i++ {
		m2 = m2.Set(fmt.Sprintf("new-%d", i), 10_000+i)
	}
	for i := 0; i < 300; i++ {
		m2 = m2.Delete(fmt.Sprintf("orig-%d", i))
	}

	if got := m2.Len(); got != 1000-300+500 {
		t.Fatalf("m2.Len() = %d, want %d", got, 1200)
	}

	checkContents(t, m1, original, "TestPersistence m1 after m2 mutation")

	// Old versions must still work through the derived map's history.
	if v, ok := m1.Get("orig-0"); !ok || v != 0 {
		t.Fatalf("m1.Get(orig-0) = %d, %v; want 0, true", v, ok)
	}
	if _, ok := m2.Get("orig-0"); ok {
		t.Fatal("m2.Get(orig-0) present, want absent")
	}
	if v, ok := m2.Get("orig-999"); !ok || v != 999 {
		t.Fatalf("m2.Get(orig-999) = %d, %v; want 999, true", v, ok)
	}
}

func TestPersistenceCollisions(t *testing.T) {
	m1 := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) })
	expected := make(map[string]int, 400)
	for i := 0; i < 400; i++ {
		k := fmt.Sprintf("col-%d", i)
		m1 = m1.Set(k, i)
		expected[k] = i
	}

	m2 := m1
	// Replace the value of every existing key: forces in-place updates
	// inside collision nodes, which must not be visible in m1.
	for i := 0; i < 400; i++ {
		m2 = m2.Set(fmt.Sprintf("col-%d", i), 100_000+i)
	}
	for i := 0; i < 100; i++ {
		m2 = m2.Delete(fmt.Sprintf("col-%d", i))
	}
	for i := 0; i < 100; i++ {
		m2 = m2.Set(fmt.Sprintf("fresh-%d", i), 200_000+i)
	}

	if got := m2.Len(); got != 400-100+100 {
		t.Fatalf("m2.Len() = %d, want %d", got, 400)
	}

	if m1.Len() != len(expected) {
		t.Fatalf("m1.Len() = %d, want %d", m1.Len(), len(expected))
	}
	for k, want := range expected {
		if v, ok := m1.Get(k); !ok || v != want {
			t.Fatalf("m1.Get(%q) = %d, %v; want %d, true", k, v, ok, want)
		}
	}
	checkContents(t, m1, expected, "TestPersistenceCollisions m1 after m2 mutation")
}

func TestPersistenceReplace(t *testing.T) {
	run := func(t *testing.T, base Map[string, int], context string) {
		t.Helper()
		m1 := base
		original := make(map[string]int, 2000)
		for i := 0; i < 2000; i++ {
			k := fmt.Sprintf("pr-%d", i)
			m1 = m1.Set(k, i)
			original[k] = i
		}

		// Replace the value of every existing key on the immutable map.
		m2 := m1
		replaced := make(map[string]int, 2000)
		for i := 0; i < 2000; i++ {
			k := fmt.Sprintf("pr-%d", i)
			m2 = m2.Set(k, 500_000+i)
			replaced[k] = 500_000 + i
		}

		checkContents(t, m2, replaced, context+" m2 after replacements")

		// m1 must be completely unchanged: Len, all Gets, and Range.
		if m1.Len() != len(original) {
			t.Fatalf("%s: m1.Len() = %d, want %d", context, m1.Len(), len(original))
		}
		for k, want := range original {
			if v, ok := m1.Get(k); !ok || v != want {
				t.Fatalf("%s: m1.Get(%q) = %d, %v; want %d, true", context, k, v, ok, want)
			}
		}
		checkContents(t, m1, original, context+" m1 after replacements")
	}

	var zero Map[string, int]
	run(t, zero, "TestPersistenceReplace")

	colliding := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) })
	run(t, colliding, "TestPersistenceReplace/collisions")
}

func TestWriteToFrozen(t *testing.T) {
	run := func(t *testing.T, base Map[string, int], context string) {
		t.Helper()
		rng := rand.New(rand.NewPCG(1234, 5678))
		keys := make([]string, 3000)
		for i := range keys {
			keys[i] = fmt.Sprintf("wf-%d", i)
		}

		m := base.Mutable()
		for i := 0; i < 2000; i++ {
			m = m.Set(keys[i], i)
		}

		f := m.Freeze()
		want := make(map[string]int, 2000)
		f.Range(func(k string, v int) bool {
			want[k] = v
			return true
		})
		assertFrozen(t, f, want, context+" f before writes")

		// Write directly to a copy of the frozen map: existing keys, new
		// keys, and deletes. None of this may be visible in f.
		g := f
		for i := 0; i < 3000; i++ {
			k := keys[rng.IntN(len(keys))]
			switch op := rng.IntN(10); {
			case op < 6:
				g = g.Set(k, rng.IntN(1_000_000))
			case op < 8:
				g = g.Delete(k)
			default:
				g = g.Set(fmt.Sprintf("extra-%d", rng.IntN(500)), rng.IntN(1_000_000))
			}
		}

		assertFrozen(t, f, want, context+" f after writes to g")

		// Repeat against the same frozen map to catch state leaked by the
		// first round of writes.
		g2 := f
		for i := 0; i < 3000; i++ {
			k := keys[rng.IntN(len(keys))]
			if rng.IntN(2) == 0 {
				g2 = g2.Set(k, rng.IntN(1_000_000))
			} else {
				g2 = g2.Delete(k)
			}
		}
		assertFrozen(t, f, want, context+" f after writes to g2")
	}

	var zero Map[string, int]
	run(t, zero, "TestWriteToFrozen")

	colliding := newWithHash[string, int](func(s string) uint64 { return uint64(len(s) % 4) })
	run(t, colliding, "TestWriteToFrozen/collisions")
}

func TestDeleteAbsentReturnsSame(t *testing.T) {
	var m Map[string, int]
	for i := 0; i < 100; i++ {
		m = m.Set(fmt.Sprintf("k%d", i), i)
	}
	m2 := m.Delete("absent")
	if m2.Len() != m.Len() {
		t.Fatalf("Len = %d after deleting absent key, want %d", m2.Len(), m.Len())
	}
	if m2.root != m.root {
		t.Fatal("deleting an absent key did not preserve the root node")
	}
	for i := 0; i < 100; i++ {
		k := fmt.Sprintf("k%d", i)
		if v, ok := m2.Get(k); !ok || v != i {
			t.Fatalf("Get(%q) = %d, %v; want %d, true", k, v, ok, i)
		}
	}
}

func TestRangeStops(t *testing.T) {
	var m Map[string, int]
	for i := 0; i < 1000; i++ {
		m = m.Set(fmt.Sprintf("k%d", i), i)
	}
	visited := 0
	m.Range(func(k string, v int) bool {
		visited++
		return visited < 5
	})
	if visited != 5 {
		t.Fatalf("Range visited %d entries after stop at 5", visited)
	}
}

func benchmarkBuild(b *testing.B, n int) Map[string, int] {
	b.Helper()
	var m Map[string, int]
	for i := 0; i < n; i++ {
		m = m.Set(fmt.Sprintf("bench-key-%d", i), i)
	}
	return m
}

func benchmarkBuildMutable(b *testing.B, n int) Map[string, int] {
	b.Helper()
	m := Map[string, int]{}.Mutable()
	for i := 0; i < n; i++ {
		m = m.Set(fmt.Sprintf("bench-key-%d", i), i)
	}
	return m
}

func benchmarkKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("bench-key-%d", i)
	}
	return keys
}

func BenchmarkSet(b *testing.B) {
	const n = 1_000_000
	m := benchmarkBuild(b, n)
	keys := benchmarkKeys(n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m = m.Set(keys[i%n], i)
	}
}

func BenchmarkSetMutable(b *testing.B) {
	const n = 1_000_000
	m := benchmarkBuildMutable(b, n)
	keys := benchmarkKeys(n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m = m.Set(keys[i%n], i)
	}
}

func BenchmarkGet(b *testing.B) {
	const n = 1_000_000
	m := benchmarkBuild(b, n)
	keys := benchmarkKeys(n)
	b.ResetTimer()
	var sink int
	for i := 0; i < b.N; i++ {
		v, _ := m.Get(keys[i%n])
		sink += v
	}
	_ = sink
}
