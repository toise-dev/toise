package pmap

import "math/bits"

// NumParts returns the number of independently traversable parts of the map.
// It returns 0 for an empty map, 1 if the root is a collision node, and
// otherwise 1 (the root's inline entries) plus the number of the root's
// child subtrees. The map must not be written while NumParts runs; on a
// frozen map it is safe to call from many goroutines at once.
func (m Map[K, V]) NumParts() int {
	if m.root == nil {
		return 0
	}
	if m.root.collision {
		return 1
	}
	return 1 + len(m.root.children)
}

// RangePart calls fn for each key/value pair in part p of the map, stopping
// if fn returns false. Part 0 holds the root's inline entries (for a
// collision root, all of its entries); part i >= 1 holds the entire subtree
// rooted at children[i-1]. An out-of-range p yields nothing. Concatenating
// parts 0 through NumParts()-1 yields exactly the sequence Range yields, in
// the same order. The map must not be written while RangePart runs; on a
// frozen map it is safe to call from many goroutines at once.
func (m Map[K, V]) RangePart(p int, fn func(k K, v V) bool) {
	r := m.root
	if r == nil || p < 0 {
		return
	}
	if r.collision {
		if p == 0 {
			rangeNode(r, fn)
		}
		return
	}
	if p == 0 {
		for i := range r.keys {
			if !fn(r.keys[i], r.vals[i]) {
				return
			}
		}
		return
	}
	if i := p - 1; i < len(r.children) {
		rangeNode(r.children[i], fn)
	}
}

// PartOf returns the part that holds k if k is present. For an empty map or
// a collision root it returns 0. For an absent key the result is some valid
// part; callers use it only to choose where to look. The map must not be
// written while PartOf runs; on a frozen map it is safe to call from many
// goroutines at once.
func (m Map[K, V]) PartOf(k K) int {
	r := m.root
	if r == nil || r.collision {
		return 0
	}
	bit := uint32(1) << chunk(m.hashKey(string(k)), 0)
	if r.nodemap&bit != 0 {
		return 1 + bits.OnesCount32(r.nodemap&(bit-1))
	}
	return 0
}
