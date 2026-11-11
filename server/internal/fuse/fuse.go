// Package fuse is a binary fuse filter with 8-bit fingerprints (Graf and
// Lemire, "Binary Fuse Filters: Fast and Smaller Than Xor Filters", 2022): a
// set of 64-bit keys in about 9 bits a key (more for small sets) that answers
// "may k be in the set?". It never says no for a key in the set, and says yes
// for about 1 key in 256 that isn't.
//
// The filter is an array of bytes cut into segments of SegmentLength. A key's
// hash picks a segment s < SegmentCount and one slot in each of s, s+1 and s+2;
// the filter is built so that, for every key in the set, the three slots XOR to
// the key's 8-bit fingerprint (also from its hash).
package fuse

import (
	"errors"
	"math"
	"math/bits"
	"slices"

	"sefaria/internal/assert"
)

// Filter is a built filter. Fingerprints holds (SegmentCount+2) × SegmentLength
// bytes; it is empty for an empty set.
type Filter struct {
	Seed          uint64
	SegmentLength uint32 // a power of 2
	SegmentCount  uint32
	Fingerprints  []uint8
}

// Contains reports whether key may be in the set.
func (f *Filter) Contains(key uint64) bool {
	if len(f.Fingerprints) == 0 {
		return false
	}
	h := mix(key, f.Seed)
	a, b, c := f.slots(h)
	fp := f.Fingerprints
	return fingerprint(h) == fp[a]^fp[b]^fp[c]
}

// Size is the filter's length in bytes, as Fingerprints would hold it.
func Size(segmentLength, segmentCount uint32) int {
	if segmentCount == 0 {
		return 0
	}
	return int(segmentCount+2) * int(segmentLength)
}

// slots are hash h's three slots: one in each of segments s, s+1 and s+2.
func (f *Filter) slots(h uint64) (uint32, uint32, uint32) {
	hi, _ := bits.Mul64(h, uint64(f.SegmentCount)*uint64(f.SegmentLength))
	a := uint32(hi)
	b := a + f.SegmentLength
	c := b + f.SegmentLength
	mask := f.SegmentLength - 1
	b ^= uint32(h>>18) & mask
	c ^= uint32(h) & mask
	return a, b, c
}

func fingerprint(h uint64) uint8 { return uint8(h ^ h>>32) }

// mix is murmur3's 64-bit finaliser of key+seed; a bijection for a given seed,
// so distinct keys never share a hash.
func mix(key, seed uint64) uint64 {
	h := key + seed
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

func splitmix64(x *uint64) uint64 {
	*x += 0x9e3779b97f4a7c15
	z := *x
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return z ^ z>>31
}

// New builds the filter of keys (duplicates allowed; keys is not changed).
func New(keys []uint64) (*Filter, error) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	n := len(keys)
	if n == 0 {
		return &Filter{}, nil
	}
	segLen, segCount := params(n)
	rng := uint64(n)
	for attempt := 0; attempt < 100; attempt++ {
		// A failed peel is rare and a new seed nearly always does; after
		// several in a row, give the keys more room.
		if attempt > 0 && attempt%10 == 0 {
			segCount++
		}
		f := &Filter{Seed: splitmix64(&rng), SegmentLength: segLen, SegmentCount: segCount}
		if f.populate(keys) {
			if assert.On {
				for _, k := range keys {
					assert.That(f.Contains(k), "the filter lacks key %#x of its own set: it must never say no for one", k)
				}
			}
			return f, nil
		}
	}
	return nil, errors.New("fuse: could not build the filter")
}

// params are the segment length and count for n keys, as the paper's
// reference implementation sizes them (about 1.125 slots a key for large n,
// more for small).
func params(n int) (segLen, segCount uint32) {
	l := 4
	if n > 1 {
		l = 1 << int(math.Floor(math.Log(float64(n))/math.Log(3.33)+2.25))
	}
	l = min(max(l, 4), 1<<18)
	factor := 4.0
	if n > 1 {
		factor = math.Max(1.125, 0.875+0.25*math.Log(1e6)/math.Log(float64(n)))
	}
	capacity := int(math.Round(float64(n) * factor))
	count := max(1, (capacity+l-1)/l-2)
	return uint32(l), uint32(count)
}

// populate fills f.Fingerprints for keys (distinct) by peeling: a slot that
// only one key uses gives that key's equation a free variable, so the key is
// set aside and removed from its other slots, freeing more. If every key gets
// set aside, the slots are assigned in reverse order, each key setting its free
// slot so that its three XOR to its fingerprint. Keys assigned after it only
// write their own free slots, which it never used.
func (f *Filter) populate(keys []uint64) bool {
	size := Size(f.SegmentLength, f.SegmentCount)
	count := make([]uint32, size) // keys using each slot
	xor := make([]uint64, size)   // XOR of their hashes: the hash itself when one is left
	for _, k := range keys {
		h := mix(k, f.Seed)
		a, b, c := f.slots(h)
		for _, s := range [3]uint32{a, b, c} {
			count[s]++
			xor[s] ^= h
		}
	}
	queue := make([]uint32, 0, size)
	for s, n := range count {
		if n == 1 {
			queue = append(queue, uint32(s))
		}
	}
	order := make([]uint64, 0, len(keys)) // hashes, in peeling order
	free := make([]uint32, 0, len(keys))  // each one's free slot
	for len(queue) > 0 {
		s := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if count[s] != 1 {
			continue
		}
		h := xor[s]
		order = append(order, h)
		free = append(free, s)
		a, b, c := f.slots(h)
		for _, t := range [3]uint32{a, b, c} {
			count[t]--
			xor[t] ^= h
			if count[t] == 1 {
				queue = append(queue, t)
			}
		}
	}
	if len(order) != len(keys) {
		return false
	}
	fp := make([]uint8, size)
	for i := len(order) - 1; i >= 0; i-- {
		h := order[i]
		a, b, c := f.slots(h)
		fp[free[i]] ^= fingerprint(h) ^ fp[a] ^ fp[b] ^ fp[c]
	}
	f.Fingerprints = fp
	return true
}

// Slots are the positions in Fingerprints that Contains(key) reads.
func (f *Filter) Slots(key uint64) (uint32, uint32, uint32) { return f.slots(mix(key, f.Seed)) }
