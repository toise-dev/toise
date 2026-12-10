// Package pmap implements an immutable (persistent) hash map with structural
// sharing, based on a bitmap-compressed hash array mapped trie (HAMT).
//
// Every operation returns a new Map and never mutates the receiver or any
// node reachable from it. This allows a writer holding a lock to derive and
// publish a new version in O(log32 n) while readers iterate an older version
// without any lock.
package pmap

import (
	"hash/maphash"
	"math/bits"
	"slices"
)

// seed is initialized at package variable declaration time, so the zero-value
// Map is usable without any init setup.
var seed = maphash.MakeSeed()

const (
	chunkBits = 5
	chunkMask = uint32(1)<<chunkBits - 1
	// Beyond this depth all 64 hash bits have been consumed (13*5 >= 64), so
	// remaining collisions are resolved by comparing keys.
	maxDepth = 13
)

// Map is an immutable hash map. The zero value is a valid empty map.
type Map[K ~string, V any] struct {
	root node[K, V]
	n    int
	// hash is nil in normal use, meaning "use maphash with the package
	// seed". Tests use newWithHash to force collisions.
	hash func(string) uint64
}

type node[K ~string, V any] interface {
	isNode()
}

// entry is a single key/value child stored directly in a parent's slot.
type entry[K ~string, V any] struct {
	key  K
	val  V
	hash uint64
}

func (*entry[K, V]) isNode() {}

// bitmapNode maps 5-bit chunks of the hash to children. A set bit at position
// i means a child exists for chunk i; children are stored in chunk order.
type bitmapNode[K ~string, V any] struct {
	bitmap   uint32
	children []node[K, V]
}

func (*bitmapNode[K, V]) isNode() {}

// collisionNode holds entries whose hashes agree on every chunk; they are
// disambiguated by key comparison.
type collisionNode[K ~string, V any] struct {
	entries []entry[K, V]
}

func (*collisionNode[K, V]) isNode() {}

func newWithHash[K ~string, V any](h func(string) uint64) Map[K, V] {
	return Map[K, V]{hash: h}
}

func (m Map[K, V]) hashKey(s string) uint64 {
	if m.hash != nil {
		return m.hash(s)
	}
	return maphash.String(seed, s)
}

// Len returns the number of entries in the map.
func (m Map[K, V]) Len() int {
	return m.n
}

func chunk(h uint64, depth int) uint32 {
	return uint32(h>>(chunkBits*depth)) & chunkMask
}

// Get returns the value stored for k.
func (m Map[K, V]) Get(k K) (V, bool) {
	h := m.hashKey(string(k))
	n := m.root
	var zero V
	for depth := 0; ; depth++ {
		switch t := n.(type) {
		case nil:
			return zero, false
		case *entry[K, V]:
			if t.hash == h && t.key == k {
				return t.val, true
			}
			return zero, false
		case *collisionNode[K, V]:
			for i := range t.entries {
				if t.entries[i].key == k {
					return t.entries[i].val, true
				}
			}
			return zero, false
		case *bitmapNode[K, V]:
			bit := uint32(1) << chunk(h, depth)
			if t.bitmap&bit == 0 {
				return zero, false
			}
			n = t.children[bits.OnesCount32(t.bitmap&(bit-1))]
		}
	}
}

// Set returns a new map with k bound to v. The receiver is unchanged.
func (m Map[K, V]) Set(k K, v V) Map[K, V] {
	h := m.hashKey(string(k))
	root, delta := setNode(m.root, k, v, h, 0)
	return Map[K, V]{root: root, n: m.n + delta, hash: m.hash}
}

func setNode[K ~string, V any](n node[K, V], k K, v V, h uint64, depth int) (node[K, V], int) {
	switch t := n.(type) {
	case nil:
		return &entry[K, V]{key: k, val: v, hash: h}, 1
	case *entry[K, V]:
		if t.key == k {
			return &entry[K, V]{key: k, val: v, hash: h}, 0
		}
		return combine(t, &entry[K, V]{key: k, val: v, hash: h}, depth), 1
	case *collisionNode[K, V]:
		for i := range t.entries {
			if t.entries[i].key == k {
				entries := slices.Clone(t.entries)
				entries[i].val = v
				return &collisionNode[K, V]{entries: entries}, 0
			}
		}
		entries := make([]entry[K, V], 0, len(t.entries)+1)
		entries = append(entries, t.entries...)
		entries = append(entries, entry[K, V]{key: k, val: v, hash: h})
		return &collisionNode[K, V]{entries: entries}, 1
	case *bitmapNode[K, V]:
		bit := uint32(1) << chunk(h, depth)
		idx := bits.OnesCount32(t.bitmap & (bit - 1))
		if t.bitmap&bit == 0 {
			children := make([]node[K, V], len(t.children)+1)
			copy(children, t.children[:idx])
			children[idx] = &entry[K, V]{key: k, val: v, hash: h}
			copy(children[idx+1:], t.children[idx:])
			return &bitmapNode[K, V]{bitmap: t.bitmap | bit, children: children}, 1
		}
		child, delta := setNode(t.children[idx], k, v, h, depth+1)
		children := slices.Clone(t.children)
		children[idx] = child
		return &bitmapNode[K, V]{bitmap: t.bitmap, children: children}, delta
	}
	return n, 0
}

// combine merges two entries whose hashes agree on all chunks below depth.
func combine[K ~string, V any](a, b *entry[K, V], depth int) node[K, V] {
	if depth == maxDepth {
		return &collisionNode[K, V]{entries: []entry[K, V]{*a, *b}}
	}
	ca, cb := chunk(a.hash, depth), chunk(b.hash, depth)
	if ca == cb {
		return &bitmapNode[K, V]{
			bitmap:   uint32(1) << ca,
			children: []node[K, V]{combine(a, b, depth+1)},
		}
	}
	bm := uint32(1)<<ca | uint32(1)<<cb
	if ca < cb {
		return &bitmapNode[K, V]{bitmap: bm, children: []node[K, V]{a, b}}
	}
	return &bitmapNode[K, V]{bitmap: bm, children: []node[K, V]{b, a}}
}

// Delete returns a new map without k. If k is absent, the receiver itself is
// returned, sharing the same root.
func (m Map[K, V]) Delete(k K) Map[K, V] {
	h := m.hashKey(string(k))
	root, delta := deleteNode[K, V](m.root, k, h, 0)
	if delta == 0 {
		return m
	}
	return Map[K, V]{root: root, n: m.n + delta, hash: m.hash}
}

func deleteNode[K ~string, V any](n node[K, V], k K, h uint64, depth int) (node[K, V], int) {
	switch t := n.(type) {
	case nil:
		return nil, 0
	case *entry[K, V]:
		if t.hash == h && t.key == k {
			return nil, -1
		}
		return t, 0
	case *collisionNode[K, V]:
		for i := range t.entries {
			if t.entries[i].key != k {
				continue
			}
			if len(t.entries) == 2 {
				other := t.entries[1-i]
				return &entry[K, V]{key: other.key, val: other.val, hash: other.hash}, -1
			}
			entries := make([]entry[K, V], 0, len(t.entries)-1)
			entries = append(entries, t.entries[:i]...)
			entries = append(entries, t.entries[i+1:]...)
			return &collisionNode[K, V]{entries: entries}, -1
		}
		return t, 0
	case *bitmapNode[K, V]:
		bit := uint32(1) << chunk(h, depth)
		if t.bitmap&bit == 0 {
			return t, 0
		}
		idx := bits.OnesCount32(t.bitmap & (bit - 1))
		child, delta := deleteNode[K, V](t.children[idx], k, h, depth+1)
		if delta == 0 {
			return t, 0
		}
		if child == nil {
			if len(t.children) == 1 {
				return nil, -1
			}
			children := make([]node[K, V], 0, len(t.children)-1)
			children = append(children, t.children[:idx]...)
			children = append(children, t.children[idx+1:]...)
			return &bitmapNode[K, V]{bitmap: t.bitmap &^ bit, children: children}, -1
		}
		children := slices.Clone(t.children)
		children[idx] = child
		// Collapse a node left with a single entry child so the structure
		// stays canonical enough; Get still works because entries are
		// matched by key regardless of depth.
		if len(children) == 1 {
			if e, ok := children[0].(*entry[K, V]); ok {
				return e, -1
			}
		}
		return &bitmapNode[K, V]{bitmap: t.bitmap, children: children}, -1
	}
	return n, 0
}

// Range calls fn for every entry in unspecified order. Iteration stops when fn
// returns false.
func (m Map[K, V]) Range(fn func(k K, v V) bool) {
	rangeNode(m.root, fn)
}

func rangeNode[K ~string, V any](n node[K, V], fn func(K, V) bool) bool {
	switch t := n.(type) {
	case nil:
		return true
	case *entry[K, V]:
		return fn(t.key, t.val)
	case *collisionNode[K, V]:
		for i := range t.entries {
			if !fn(t.entries[i].key, t.entries[i].val) {
				return false
			}
		}
		return true
	case *bitmapNode[K, V]:
		for _, c := range t.children {
			if !rangeNode(c, fn) {
				return false
			}
		}
		return true
	}
	return true
}
