// Package pmap implements an immutable (persistent) hash map with structural
// sharing, based on a compressed hash-array mapped prefix-tree (CHAMP).
//
// Key/value pairs are stored inline in the trie nodes (flat slices per node)
// instead of one heap object per entry, so the number of objects the garbage
// collector has to track grows with the number of nodes, not the number of
// entries.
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
	chunkMask = uint64(1)<<chunkBits - 1
)

// editToken identifies one ownership epoch of a mutable map lineage. Nodes
// carrying a token may be modified in place only by the map holding that
// token. The struct is deliberately non-zero sized so that two live tokens
// can never share an address.
type editToken struct{ _ byte }

// Map is an immutable hash map. The zero value is a valid empty map.
type Map[K ~string, V any] struct {
	root *node[K, V]
	n    int
	// owner is nil for a regular (immutable or frozen) map: every write
	// copies the path. It is non-nil for a map obtained from Mutable: nodes
	// carrying the same token are modified in place on write.
	owner *editToken
	// hash is nil in normal use, meaning "use maphash with the package
	// seed". Tests use newWithHash to force collisions.
	hash func(string) uint64
}

// node is one trie level. A set bit at position i in datamap means an inline
// key/value pair exists for chunk i; a set bit in nodemap means a sub-node
// exists for chunk i. Entries and children are stored in chunk order, so the
// position of an entry is the population count of the map bits below it.
type node[K ~string, V any] struct {
	datamap uint32
	nodemap uint32
	keys    []K
	vals    []V
	// hashes caches each inline entry's full hash: when a different key
	// lands on an occupied data slot, the two entries must be pushed one
	// level down and re-split by their remaining hash bits, and the hash
	// function is not available at that point.
	hashes   []uint64
	children []*node[K, V]
	owner    *editToken
	// collision is set when every entry shares the same full 64-bit hash;
	// datamap, nodemap and children are unused in that case.
	collision bool
}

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
	return uint32(h >> (chunkBits * depth) & chunkMask)
}

// clone returns a copy of n bound to ownership own. The backing arrays are
// always fresh: a node carrying a live edit token may be edited in place
// later, and no backing array may be shared between two versions of which
// either can still be written to.
func (n *node[K, V]) clone(own *editToken) *node[K, V] {
	return &node[K, V]{
		datamap:   n.datamap,
		nodemap:   n.nodemap,
		keys:      slices.Clone(n.keys),
		vals:      slices.Clone(n.vals),
		hashes:    slices.Clone(n.hashes),
		children:  slices.Clone(n.children),
		owner:     own,
		collision: n.collision,
	}
}

func insertAt[T any](s []T, i int, v T) []T {
	var zero T
	s = append(s, zero)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

func removeAt[T any](s []T, i int) []T {
	copy(s[i:], s[i+1:])
	var zero T
	s[len(s)-1] = zero
	return s[:len(s)-1]
}

// Get returns the value stored for k.
func (m Map[K, V]) Get(k K) (v V, ok bool) {
	h := m.hashKey(string(k))
	n := m.root
	for depth := 0; n != nil; depth++ {
		if n.collision {
			for i := range n.keys {
				if n.keys[i] == k {
					return n.vals[i], true
				}
			}
			return v, false
		}
		bit := uint32(1) << chunk(h, depth)
		if n.datamap&bit != 0 {
			i := bits.OnesCount32(n.datamap & (bit - 1))
			if n.hashes[i] == h && n.keys[i] == k {
				return n.vals[i], true
			}
			return v, false
		}
		if n.nodemap&bit != 0 {
			n = n.children[bits.OnesCount32(n.nodemap&(bit-1))]
			continue
		}
		return v, false
	}
	return v, false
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

func setNode[K ~string, V any](n *node[K, V], k K, v V, h uint64, depth int, own *editToken) (out *node[K, V], delta int) {
	if n == nil {
		return &node[K, V]{
			datamap: uint32(1) << chunk(h, depth),
			keys:    []K{k},
			vals:    []V{v},
			hashes:  []uint64{h},
			owner:   own,
		}, 1
	}
	owned := own != nil && n.owner == own
	if n.collision {
		for i := range n.keys {
			if n.keys[i] != k {
				continue
			}
			if owned {
				n.vals[i] = v
				return n, 0
			}
			c := n.clone(own)
			c.vals[i] = v
			return c, 0
		}
		if owned {
			n.keys = append(n.keys, k)
			n.vals = append(n.vals, v)
			n.hashes = append(n.hashes, h)
			return n, 1
		}
		c := n.clone(own)
		c.keys = append(c.keys, k)
		c.vals = append(c.vals, v)
		c.hashes = append(c.hashes, h)
		return c, 1
	}
	bit := uint32(1) << chunk(h, depth)
	if n.datamap&bit != 0 {
		i := bits.OnesCount32(n.datamap & (bit - 1))
		if n.keys[i] == k {
			if owned {
				n.vals[i] = v
				return n, 0
			}
			c := n.clone(own)
			c.vals[i] = v
			return c, 0
		}
		// A different key occupies the slot: push both entries one level
		// down and re-split them by the remaining hash bits.
		sub := split(n.keys[i], n.vals[i], n.hashes[i], k, v, h, depth+1, own)
		if owned {
			target := n
			target.keys = removeAt(target.keys, i)
			target.vals = removeAt(target.vals, i)
			target.hashes = removeAt(target.hashes, i)
			target.datamap &^= bit
			j := bits.OnesCount32(target.nodemap & (bit - 1))
			target.children = insertAt(target.children, j, sub)
			target.nodemap |= bit
			return target, 1
		}
		c := n.clone(own)
		c.keys = removeAt(c.keys, i)
		c.vals = removeAt(c.vals, i)
		c.hashes = removeAt(c.hashes, i)
		c.datamap &^= bit
		j := bits.OnesCount32(c.nodemap & (bit - 1))
		c.children = insertAt(c.children, j, sub)
		c.nodemap |= bit
		return c, 1
	}
	if n.nodemap&bit != 0 {
		i := bits.OnesCount32(n.nodemap & (bit - 1))
		child, delta := setNode(n.children[i], k, v, h, depth+1, own)
		if child == n.children[i] {
			return n, delta
		}
		if owned {
			n.children[i] = child
			return n, delta
		}
		c := n.clone(own)
		c.children[i] = child
		return c, delta
	}
	// The slot is free: store the pair inline.
	i := bits.OnesCount32(n.datamap & (bit - 1))
	if owned {
		n.keys = insertAt(n.keys, i, k)
		n.vals = insertAt(n.vals, i, v)
		n.hashes = insertAt(n.hashes, i, h)
		n.datamap |= bit
		return n, 1
	}
	c := n.clone(own)
	c.keys = insertAt(c.keys, i, k)
	c.vals = insertAt(c.vals, i, v)
	c.hashes = insertAt(c.hashes, i, h)
	c.datamap |= bit
	return c, 1
}

// split builds the sub-node that disambiguates two entries whose hashes agree
// on every chunk below depth. Equal full hashes can never be separated, so
// they yield a collision node; otherwise the recursion ends because all 64
// hash bits are consumed by the first 13 levels.
func split[K ~string, V any](k1 K, v1 V, h1 uint64, k2 K, v2 V, h2 uint64, depth int, own *editToken) *node[K, V] {
	if h1 == h2 {
		return &node[K, V]{
			keys:      []K{k1, k2},
			vals:      []V{v1, v2},
			hashes:    []uint64{h1, h2},
			owner:     own,
			collision: true,
		}
	}
	c1, c2 := chunk(h1, depth), chunk(h2, depth)
	if c1 == c2 {
		return &node[K, V]{
			nodemap:  uint32(1) << c1,
			children: []*node[K, V]{split(k1, v1, h1, k2, v2, h2, depth+1, own)},
			owner:    own,
		}
	}
	// Entries are stored in chunk order, as popcount-based indexing relies on.
	if c1 > c2 {
		k1, k2 = k2, k1
		v1, v2 = v2, v1
		h1, h2 = h2, h1
		c1, c2 = c2, c1
	}
	return &node[K, V]{
		datamap: uint32(1)<<c1 | uint32(1)<<c2,
		keys:    []K{k1, k2},
		vals:    []V{v1, v2},
		hashes:  []uint64{h1, h2},
		owner:   own,
	}
}

// Delete returns a new map without k. If k is absent, the receiver itself is
// returned, sharing the same root. On a map obtained from Mutable, nodes on
// the write path that carry the map's edit token are modified in place; the
// returned map keeps the same owner.
func (m Map[K, V]) Delete(k K) Map[K, V] {
	h := m.hashKey(string(k))
	root, delta := deleteNode(m.root, k, h, 0, m.owner)
	if delta == 0 {
		return m
	}
	return Map[K, V]{root: root, n: m.n + delta, owner: m.owner, hash: m.hash}
}

func deleteNode[K ~string, V any](n *node[K, V], k K, h uint64, depth int, own *editToken) (out *node[K, V], delta int) {
	if n == nil {
		return nil, 0
	}
	owned := own != nil && n.owner == own
	if n.collision {
		for i := range n.keys {
			if n.keys[i] != k {
				continue
			}
			if len(n.keys) == 2 {
				// A single leftover entry becomes a regular inline node so
				// the parent can fold it into itself (canonical form).
				other := 1 - i
				return &node[K, V]{
					datamap: uint32(1) << chunk(h, depth),
					keys:    []K{n.keys[other]},
					vals:    []V{n.vals[other]},
					hashes:  []uint64{n.hashes[other]},
					owner:   own,
				}, -1
			}
			if owned {
				n.keys = removeAt(n.keys, i)
				n.vals = removeAt(n.vals, i)
				n.hashes = removeAt(n.hashes, i)
				return n, -1
			}
			c := n.clone(own)
			c.keys = removeAt(c.keys, i)
			c.vals = removeAt(c.vals, i)
			c.hashes = removeAt(c.hashes, i)
			return c, -1
		}
		return n, 0
	}
	bit := uint32(1) << chunk(h, depth)
	if n.datamap&bit != 0 {
		i := bits.OnesCount32(n.datamap & (bit - 1))
		if n.keys[i] != k {
			return n, 0
		}
		if len(n.keys) == 1 && len(n.children) == 0 {
			return nil, -1
		}
		if owned {
			n.keys = removeAt(n.keys, i)
			n.vals = removeAt(n.vals, i)
			n.hashes = removeAt(n.hashes, i)
			n.datamap &^= bit
			return n, -1
		}
		c := n.clone(own)
		c.keys = removeAt(c.keys, i)
		c.vals = removeAt(c.vals, i)
		c.hashes = removeAt(c.hashes, i)
		c.datamap &^= bit
		return c, -1
	}
	if n.nodemap&bit != 0 {
		i := bits.OnesCount32(n.nodemap & (bit - 1))
		child, delta := deleteNode(n.children[i], k, h, depth+1, own)
		if delta == 0 {
			return n, 0
		}
		target := n
		if !owned {
			target = n.clone(own)
		}
		if child == nil {
			target.children = removeAt(target.children, i)
			target.nodemap &^= bit
			if len(target.children) == 0 && len(target.keys) == 0 {
				return nil, -1
			}
			return target, -1
		}
		if len(child.keys) == 1 && len(child.children) == 0 && !child.collision {
			// Fold a sub-node left with a single entry back into this node
			// so the structure stays canonical.
			target.children = removeAt(target.children, i)
			target.nodemap &^= bit
			j := bits.OnesCount32(target.datamap & (bit - 1))
			target.keys = insertAt(target.keys, j, child.keys[0])
			target.vals = insertAt(target.vals, j, child.vals[0])
			target.hashes = insertAt(target.hashes, j, child.hashes[0])
			target.datamap |= bit
			return target, -1
		}
		target.children[i] = child
		return target, -1
	}
	return n, 0
}

// Range calls fn for every entry in unspecified order. Iteration stops when fn
// returns false.
func (m Map[K, V]) Range(fn func(k K, v V) bool) {
	rangeNode(m.root, fn)
}

func rangeNode[K ~string, V any](n *node[K, V], fn func(K, V) bool) bool {
	if n == nil {
		return true
	}
	for i := range n.keys {
		if !fn(n.keys[i], n.vals[i]) {
			return false
		}
	}
	for _, c := range n.children {
		if !rangeNode(c, fn) {
			return false
		}
	}
	return true
}
