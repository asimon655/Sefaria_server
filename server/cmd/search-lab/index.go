package main

import (
	"math/bits"
	"slices"
	"unicode/utf8"

	"sefaria/internal/bookfile"
)

// Postings maps a key (a word's or trigram's 64-bit hash) to the units
// (blocks or slots) that hold it, ascending.
type Postings map[uint64][]int32

func (p Postings) add(k uint64, u int32) {
	l := p[k]
	if len(l) == 0 || l[len(l)-1] != u {
		p[k] = append(l, u)
	}
}

// EncodedSize is what an index of p over units units takes on disk in the
// .sfi layout (SERVER_SPEC §7.2): truncated hashes as Golomb–Rice gaps
// (k = 8), a 16-byte skip entry per 256 keys, and per key its posting count
// (gamma), its first unit (⌈log₂ units⌉ bits) and gaps (gamma). For the
// block index of the production normaliser it equals the real .sfi's data.
func EncodedSize(p Postings, units int) int64 {
	n := len(p)
	if n == 0 {
		return 0
	}
	hb := min(56, max(8, bits.Len(uint(max(n-1, 1)))+8))
	hs := make([]uint64, 0, n)
	for k := range p {
		hs = append(hs, k>>(64-hb))
	}
	slices.Sort(hs)
	hs = slices.Compact(hs)
	var b int64
	for i := 1; i < len(hs); i++ {
		if i%bookfile.SkipEvery == 0 {
			continue // a group's first hash is in the skip table
		}
		b += int64((hs[i]-hs[i-1])>>bookfile.RiceK) + 1 + bookfile.RiceK
	}
	first := 0
	if units > 1 {
		first = bits.Len(uint(units - 1))
	}
	for _, l := range p {
		b += gamma(uint64(len(l))) + int64(first)
		for i := 1; i < len(l); i++ {
			b += gamma(uint64(l[i] - l[i-1]))
		}
	}
	skip := int64((len(hs)+bookfile.SkipEvery-1)/bookfile.SkipEvery) * 16
	return skip + (b+7)/8 + 2*8 // two streams, byte-aligned
}

func gamma(x uint64) int64 { return int64(2*(bits.Len64(x)-1) + 1) }

// trigrams returns the hashes of a word's rune trigrams, padded at both ends
// (so a word of one letter still has one). prefix pads the start only: the
// trigrams any word starting with w holds.
func trigrams(w string, prefix bool) []uint64 {
	rs := append([]rune{'\x01'}, []rune(w)...)
	if !prefix {
		rs = append(rs, '\x02')
	}
	if len(rs) < 3 {
		return []uint64{bookfile.Hash(string(rs))}
	}
	out := make([]uint64, 0, len(rs)-2)
	for i := 0; i+3 <= len(rs); i++ {
		out = append(out, bookfile.Hash(string(rs[i:i+3])))
	}
	return out
}

// FilterBytes is a binary fuse filter's size for n keys with 8-bit
// fingerprints (about 1.125 bytes a key, as the .sfw files), plus its entry.
func FilterBytes(n int) int64 { return int64(float64(n)*1.125) + 56 }

func runes(s string) int { return utf8.RuneCountInString(s) }
