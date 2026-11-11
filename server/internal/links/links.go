// Package links stores connections between texts (SERVER_SPEC §5.1 step 6, §6.5).
//
// links.bin is a flat array of fixed-size records, each link stored in both
// directions, sorted by (source book, source start slot). A book's records are
// the range [Book.LinksOff, Book.LinksOff+Book.LinksN), and Book.LinksSpan is the
// longest source interval, so the links touching [a, b) are found by binary
// searching to a-LinksSpan and scanning to b.
package links

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"os"
	"slices"
	"sort"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
)

// RecSize is the size of one record: six little-endian uint32s.
const RecSize = 24

// Rec is one direction of a link: source slots [SrcStart, SrcEnd) of the book
// whose range holds the record, to target slots [DstStart, DstEnd) of book
// DstBook (an index into catalog.Books). Type's low bits index
// catalog.LinkTypes; its high bits flag a side whose ref was coarser than a
// segment (a whole section, node or book), as in "Berakhot 2a".
type Rec struct {
	SrcStart, SrcEnd, DstBook, DstStart, DstEnd, Type uint32
}

const (
	srcCoarse = 1 << 31
	dstCoarse = 1 << 30
	typeMask  = dstCoarse - 1
)

// TypeID indexes catalog.LinkTypes.
func (r Rec) TypeID() int { return int(r.Type & typeMask) }

// SrcCoarse reports whether the source ref was coarser than a segment. Such
// links belong to the whole section, so segment queries and per-segment
// counts skip them (as sefaria.org does).
func (r Rec) SrcCoarse() bool { return r.Type&srcCoarse != 0 }

// Link connects slots [AStart, AEnd) of book ABook to [BStart, BEnd) of book
// BBook (indexes into catalog.Books). ACoarse and BCoarse mark sides whose
// ref was coarser than a segment.
type Link struct {
	ABook, AStart, AEnd, BBook, BStart, BEnd, Type uint32
	ACoarse, BCoarse                               bool
}

func flags(src, dst bool) uint32 {
	var f uint32
	if src {
		f |= srcCoarse
	}
	if dst {
		f |= dstCoarse
	}
	return f
}

// Assemble turns links into records: both directions, sorted, duplicates
// dropped. It sets LinksOff, LinksN and LinksSpan on books.
func Assemble(ls []Link, books []*catalog.Book) []Rec {
	type dirRec struct {
		src uint32
		Rec
	}
	recs := make([]dirRec, 0, 2*len(ls))
	for _, l := range ls {
		recs = append(recs,
			dirRec{l.ABook, Rec{l.AStart, l.AEnd, l.BBook, l.BStart, l.BEnd, l.Type | flags(l.ACoarse, l.BCoarse)}},
			dirRec{l.BBook, Rec{l.BStart, l.BEnd, l.ABook, l.AStart, l.AEnd, l.Type | flags(l.BCoarse, l.ACoarse)}})
	}
	slices.SortFunc(recs, func(x, y dirRec) int {
		return cmp.Or(cmp.Compare(x.src, y.src), cmp.Compare(x.SrcStart, y.SrcStart), cmp.Compare(x.SrcEnd, y.SrcEnd),
			cmp.Compare(x.DstBook, y.DstBook), cmp.Compare(x.DstStart, y.DstStart), cmp.Compare(x.DstEnd, y.DstEnd))
	})
	// the dump has some links twice (sometimes with different types); keep one
	recs = slices.CompactFunc(recs, func(x, y dirRec) bool {
		return x.src == y.src && x.SrcStart == y.SrcStart && x.SrcEnd == y.SrcEnd &&
			x.DstBook == y.DstBook && x.DstStart == y.DstStart && x.DstEnd == y.DstEnd
	})
	out := make([]Rec, len(recs))
	for i, r := range recs {
		out[i] = r.Rec
		b := books[r.src]
		assert.That(r.SrcStart < r.SrcEnd && int(r.SrcEnd) <= b.Slots, "link from slots [%d, %d) of %s, which has %d", r.SrcStart, r.SrcEnd, b.Title, b.Slots)
		assert.That(b.LinksN == 0 || b.LinksOff+b.LinksN == i, "%s: its records are not one run", b.Title)
		if b.LinksN == 0 {
			b.LinksOff = i
		}
		b.LinksN++
		b.LinksSpan = max(b.LinksSpan, int(r.SrcEnd-r.SrcStart))
	}
	return out
}

// Write writes records (from Assemble) to path.
func Write(path string, recs []Rec) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	var buf [RecSize]byte
	for _, r := range recs {
		for i, v := range [6]uint32{r.SrcStart, r.SrcEnd, r.DstBook, r.DstStart, r.DstEnd, r.Type} {
			binary.LittleEndian.PutUint32(buf[i*4:], v)
		}
		w.Write(buf[:])
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Table is the memory-mapped content of links.bin.
type Table []byte

func (t Table) At(i int) Rec {
	b := t[i*RecSize:]
	u := func(k int) uint32 { return binary.LittleEndian.Uint32(b[k*4:]) }
	return Rec{u(0), u(1), u(2), u(3), u(4), u(5)}
}

// Overlapping returns the records in [off, off+n) whose source interval
// intersects slots [a, b); span is the longest source interval in that range.
func (t Table) Overlapping(off, n, span, a, b int) []Rec {
	if n == 0 || len(t) == 0 {
		return nil
	}
	assert.That(a <= b && off >= 0 && (off+n)*RecSize <= len(t), "slots [%d, %d) in records [%d, %d) of %d", a, b, off, off+n, len(t)/RecSize)
	lo := sort.Search(n, func(i int) bool { return int(t.At(off+i).SrcStart) >= a-span })
	var out []Rec
	for i := lo; i < n; i++ {
		r := t.At(off + i)
		assert.That(int(r.SrcEnd-r.SrcStart) <= span, "a record spans %d slots, over its book's longest of %d: the search would miss it", r.SrcEnd-r.SrcStart, span)
		assert.That(i == lo || t.At(off+i-1).SrcStart <= r.SrcStart, "records %d and %d are out of order", off+i-1, off+i)
		if int(r.SrcStart) >= b {
			break
		}
		if int(r.SrcEnd) > a {
			out = append(out, r)
		}
	}
	return out
}

// Counts returns the number of links touching each slot of [a, b) of the book
// whose records are [off, off+n) with longest source interval span. Links to a
// whole section (SrcCoarse) are not counted, as a segment query doesn't list them.
func (t Table) Counts(off, n, span, a, b int) []int {
	c := make([]int, b-a)
	for _, r := range t.Overlapping(off, n, span, a, b) {
		if r.SrcCoarse() {
			continue
		}
		for s := max(a, int(r.SrcStart)); s < min(b, int(r.SrcEnd)); s++ {
			c[s-a]++
		}
	}
	return c
}
