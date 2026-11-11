package catalog

import (
	"encoding/json"
	"errors"

	"sefaria/internal/assert"
)

// Shape is the shape of a jagged array: at the segment level it is just a
// count N; above it, Sub holds one child shape per section (nil = empty).
// In JSON a segment-level shape is a number and others are arrays:
// Genesis is [31,25,24,...].
type Shape struct {
	N    int
	Sub  []*Shape
	Size int // number of segment slots in this subtree

	starts []int // starts[i] = slots before Sub[i]
}

var ErrOutOfRange = errors.New("out of range")

// Finalize computes Size and the slot prefix sums. Call after building or decoding.
func (s *Shape) Finalize() int {
	if s.Sub == nil {
		s.Size = s.N
		return s.Size
	}
	s.N = len(s.Sub)
	s.starts = make([]int, len(s.Sub)+1)
	for i, c := range s.Sub {
		n := 0
		if c != nil {
			n = c.Finalize()
		}
		s.starts[i+1] = s.starts[i] + n
	}
	s.Size = s.starts[len(s.Sub)]
	return s.Size
}

// Range returns the slot range [start, end) covered by the section path
// (0-based indices, possibly shorter than the depth).
func (s *Shape) Range(path []int) (int, int, error) {
	off := 0
	cur := s
	for _, i := range path {
		if i < 0 || i >= cur.N {
			return 0, 0, ErrOutOfRange
		}
		if cur.Sub == nil { // segment level
			return off + i, off + i + 1, nil
		}
		off += cur.starts[i]
		if cur = cur.Sub[i]; cur == nil { // an empty section does not exist
			return 0, 0, ErrOutOfRange
		}
	}
	return off, off + cur.Size, nil
}

// Path is the inverse of Range for a single slot: the full section path of slot.
func (s *Shape) Path(slot int) []int {
	assert.That(slot >= 0 && slot < s.Size, "slot %d of a shape of %d", slot, s.Size)
	var p []int
	cur := s
	for cur != nil {
		if cur.Sub == nil {
			return append(p, slot)
		}
		// binary search the child containing slot
		lo, hi := 0, len(cur.Sub)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if cur.starts[mid] <= slot {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		// skip empty children that share the same start
		for lo < len(cur.Sub)-1 && cur.starts[lo+1] <= slot {
			lo++
		}
		p = append(p, lo)
		slot -= cur.starts[lo]
		cur = cur.Sub[lo]
	}
	return p
}

// Merge returns the union of two shapes (max length at every level).
func Merge(a, b *Shape) *Shape {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a.Sub == nil && b.Sub == nil {
		return &Shape{N: max(a.N, b.N)}
	}
	if a.Sub == nil || b.Sub == nil { // depth mismatch; keep the deeper one
		if a.Sub == nil {
			return b
		}
		return a
	}
	n := max(len(a.Sub), len(b.Sub))
	out := &Shape{Sub: make([]*Shape, n)}
	for i := range n {
		var x, y *Shape
		if i < len(a.Sub) {
			x = a.Sub[i]
		}
		if i < len(b.Sub) {
			y = b.Sub[i]
		}
		out.Sub[i] = Merge(x, y)
	}
	return out
}

func (s *Shape) MarshalJSON() ([]byte, error) {
	if s.Sub == nil {
		return json.Marshal(s.N)
	}
	return json.Marshal(s.Sub) // nil children encode as null
}

func (s *Shape) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		return json.Unmarshal(b, &s.Sub)
	}
	return json.Unmarshal(b, &s.N)
}

// Layout assigns slot ranges depth-first from n.Shape on every jagged node
// and returns the next free slot.
func (n *Node) Layout(slot int) int {
	n.SlotStart = slot
	if n.IsJagged() {
		if n.Shape != nil {
			slot += n.Shape.Finalize()
		}
	} else {
		for _, c := range n.Children {
			slot = c.Layout(slot)
		}
	}
	n.SlotEnd = slot
	return slot
}
