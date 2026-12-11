// Package pmap implements an immutable (persistent) hash map with structural
// sharing, based on a bitmap-compressed hash array mapped trie (HAMT).
//
// Every operation returns a new Map and never mutates the receiver or any
// node reachable from it. This allows a writer holding a lock to derive and
// publish a new version in O(log32 n) while readers iterate an older version
// without any lock.
//
// As an optimization for a single writer that publishes snapshots only
// occasionally, Mutable marks a map as owned: subsequent Set/Delete calls
// modify in place the nodes created under the same ownership, instead of
// copying the whole path. Freeze turns the current version back into a
// regular immutable map that may be shared with readers.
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

// editToken identifies one ownership epoch of a mutable map lineage. Nodes
// carrying a token may be modified in place only by the map holding that
// token. The struct is deliberately non-zero sized so that two live tokens
// can never share an address.
type editToken struct{ _ byte }

// Map is an immutable hash map. The zero value is a valid empty map.
type Map[K ~string, V any] struct {
	root node[K, V]
	n    int
	// owner is nil for a regular (immutable or frozen) map: every write
	// copies the path. It is non-nil for a map obtained from Mutable: nodes
	// carrying the same token are modified in place on write.
	owner *editToken
	// hash is nil in normal use, meaning "use maphash with the package
	// seed". Tests use newWithHash to force collisions.
	hash func(string) uint64
}

type node[K ~string, V any] interface {
	isNode()
}

// entry is a single key/value child stored directly in a parent's slot.
type entry[K ~string, V any] struct {
	key   K
	val   V
	hash  uint64
	owner *editToken
}

func (*entry[K, V]) isNode() {}

// bitmapNode maps 5-bit chunks of the hash to children. A set bit at position
// i means a child exists for chunk i; children are stored in chunk order.
type bitmapNode[K ~string, V any] struct {
	bitmap   uint32
	children []node[K, V]
	owner    *editToken
}

func (*bitmapNode[K, V]) isNode() {}

// collisionNode holds entries whose hashes agree on every chunk; they are
// disambiguated by key comparison.
type collisionNode[K ~string, V any] struct {
	entries []entry[K, V]
	owner   *editToken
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

// Mutable returns a map sharing m's root but owned by a fresh edit token.
// Nodes created by Set/Delete on the returned map (and on maps derived from
// it by further writes) carry that token, so later writes whose path crosses
// them modify them in place instead of copying. The returned map and the
// maps derived from it must not be shared while writes continue: between two
// publications, only the single writer may hold them. Use Freeze to produce
// a shareable snapshot; to keep writing afterwards, continue from
// frozen.Mutable().
func (m Map[K, V]) Mutable() Map[K, V] {
	return Map[K, V]{root: m.root, n: m.n, owner: new(editToken), hash: m.hash}
}

// Freeze returns a map sharing m's root but with no edit token; subsequent
// writes to it copy the write path, as on any immutable map.
//
// The map returned by Freeze is safe to share with readers only if the
// previous mutable map is no longer written to; a writer that wants to keep
// writing must continue from frozen.Mutable(), which starts a fresh
// ownership epoch so that nodes reachable from the frozen map are never
// modified in place.
func (m Map[K, V]) Freeze() Map[K, V] {
	return Map[K, V]{root: m.root, n: m.n, hash: m.hash}
}

func chunk(h uint64, depth int) uint32 {
	return uint32(h >> (chunkBits * depth) & uint64(chunkMask))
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

// Set returns a new map with k bound to v. On a map with a nil owner (the
// zero value or a frozen map) the receiver is unchanged. On a map obtained
// from Mutable, nodes on the write path that carry the map's edit token are
// modified in place; the returned map keeps the same owner.
func (m Map[K, V]) Set(k K, v V) Map[K, V] {
	h := m.hashKey(string(k))
	root, delta := setNode(m.root, k, v, h, 0, m.owner)
	return Map[K, V]{root: root, n: m.n + delta, owner: m.owner, hash: m.hash}
}

func setNode[K ~string, V any](n node[K, V], k K, v V, h uint64, depth int, own *editToken) (out node[K, V], delta int) {
	switch t := n.(type) {
	case nil:
		return &entry[K, V]{key: k, val: v, hash: h, owner: own}, 1
	case *entry[K, V]:
		if t.key == k {
			if own != nil && t.owner == own {
				t.val = v
				return t, 0
			}
			return &entry[K, V]{key: k, val: v, hash: h, owner: own}, 0
		}
		return combine(t, &entry[K, V]{key: k, val: v, hash: h, owner: own}, depth, own), 1
	case *collisionNode[K, V]:
		for i := range t.entries {
			if t.entries[i].key == k {
				if own != nil && t.owner == own {
					t.entries[i].val = v
					return t, 0
				}
				entries := slices.Clone(t.entries)
				entries[i].val = v
				return &collisionNode[K, V]{entries: entries, owner: own}, 0
			}
		}
		if own != nil && t.owner == own {
			// In-place growth: append reuses the existing backing array
			// when capacity allows, otherwise allocates for this node only.
			t.entries = append(t.entries, entry[K, V]{key: k, val: v, hash: h, owner: own})
			return t, 1
		}
		entries := make([]entry[K, V], 0, len(t.entries)+1)
		entries = append(entries, t.entries...)
		entries = append(entries, entry[K, V]{key: k, val: v, hash: h, owner: own})
		return &collisionNode[K, V]{entries: entries, owner: own}, 1
	case *bitmapNode[K, V]:
		bit := uint32(1) << chunk(h, depth)
		idx := bits.OnesCount32(t.bitmap & (bit - 1))
		if t.bitmap&bit == 0 {
			if own != nil && t.owner == own {
				if cap(t.children) > len(t.children) {
					t.children = t.children[:len(t.children)+1]
					copy(t.children[idx+1:], t.children[idx:])
				} else {
					children := make([]node[K, V], len(t.children)+1)
					copy(children, t.children[:idx])
					copy(children[idx+1:], t.children[idx:])
					t.children = children
				}
				t.children[idx] = &entry[K, V]{key: k, val: v, hash: h, owner: own}
				t.bitmap |= bit
				return t, 1
			}
			children := make([]node[K, V], len(t.children)+1)
			copy(children, t.children[:idx])
			children[idx] = &entry[K, V]{key: k, val: v, hash: h, owner: own}
			copy(children[idx+1:], t.children[idx:])
			return &bitmapNode[K, V]{bitmap: t.bitmap | bit, children: children, owner: own}, 1
		}
		child, delta := setNode(t.children[idx], k, v, h, depth+1, own)
		if own != nil && t.owner == own {
			t.children[idx] = child
			return t, delta
		}
		children := slices.Clone(t.children)
		children[idx] = child
		return &bitmapNode[K, V]{bitmap: t.bitmap, children: children, owner: own}, delta
	}
	return n, 0
}

// combine merges two entries whose hashes agree on all chunks below depth.
func combine[K ~string, V any](a, b *entry[K, V], depth int, own *editToken) node[K, V] {
	if depth == maxDepth {
		return &collisionNode[K, V]{entries: []entry[K, V]{*a, *b}, owner: own}
	}
	ca, cb := chunk(a.hash, depth), chunk(b.hash, depth)
	if ca == cb {
		return &bitmapNode[K, V]{
			bitmap:   uint32(1) << ca,
			children: []node[K, V]{combine(a, b, depth+1, own)},
			owner:    own,
		}
	}
	bm := uint32(1)<<ca | uint32(1)<<cb
	if ca < cb {
		return &bitmapNode[K, V]{bitmap: bm, children: []node[K, V]{a, b}, owner: own}
	}
	return &bitmapNode[K, V]{bitmap: bm, children: []node[K, V]{b, a}, owner: own}
}

// Delete returns a new map without k. If k is absent, the receiver itself is
// returned, sharing the same root. On a map obtained from Mutable, nodes on
// the write path that carry the map's edit token are modified in place; the
// returned map keeps the same owner.
func (m Map[K, V]) Delete(k K) Map[K, V] {
	h := m.hashKey(string(k))
	root, delta := deleteNode[K, V](m.root, k, h, 0, m.owner)
	if delta == 0 {
		return m
	}
	return Map[K, V]{root: root, n: m.n + delta, owner: m.owner, hash: m.hash}
}

func deleteNode[K ~string, V any](n node[K, V], k K, h uint64, depth int, own *editToken) (out node[K, V], delta int) {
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
				return &entry[K, V]{key: other.key, val: other.val, hash: other.hash, owner: own}, -1
			}
			if own != nil && t.owner == own {
				copy(t.entries[i:], t.entries[i+1:])
				t.entries[len(t.entries)-1] = entry[K, V]{}
				t.entries = t.entries[:len(t.entries)-1]
				return t, -1
			}
			entries := make([]entry[K, V], 0, len(t.entries)-1)
			entries = append(entries, t.entries[:i]...)
			entries = append(entries, t.entries[i+1:]...)
			return &collisionNode[K, V]{entries: entries, owner: own}, -1
		}
		return t, 0
	case *bitmapNode[K, V]:
		bit := uint32(1) << chunk(h, depth)
		if t.bitmap&bit == 0 {
			return t, 0
		}
		idx := bits.OnesCount32(t.bitmap & (bit - 1))
		child, delta := deleteNode[K, V](t.children[idx], k, h, depth+1, own)
		if delta == 0 {
			return t, 0
		}
		owned := own != nil && t.owner == own
		if child == nil {
			if len(t.children) == 1 {
				return nil, -1
			}
			if owned {
				copy(t.children[idx:], t.children[idx+1:])
				t.children[len(t.children)-1] = nil
				t.children = t.children[:len(t.children)-1]
				t.bitmap &^= bit
				return t, -1
			}
			children := make([]node[K, V], 0, len(t.children)-1)
			children = append(children, t.children[:idx]...)
			children = append(children, t.children[idx+1:]...)
			return &bitmapNode[K, V]{bitmap: t.bitmap &^ bit, children: children, owner: own}, -1
		}
		if owned {
			t.children[idx] = child
			// Collapse a node left with a single entry child so the
			// structure stays canonical enough; Get still works because
			// entries are matched by key regardless of depth. The caller
			// replaces this node's slot with the returned entry.
			if len(t.children) == 1 {
				if e, ok := child.(*entry[K, V]); ok {
					return e, -1
				}
			}
			return t, -1
		}
		children := slices.Clone(t.children)
		children[idx] = child
		if len(children) == 1 {
			if e, ok := children[0].(*entry[K, V]); ok {
				return e, -1
			}
		}
		return &bitmapNode[K, V]{bitmap: t.bitmap, children: children, owner: own}, -1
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
