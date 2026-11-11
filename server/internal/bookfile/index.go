package bookfile

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"sort"
	"strings"

	"sefaria/internal/assert"
	"sefaria/internal/search"
)

// A book index file (docs/SERVER_SPEC.md §7, "<sha256>.sfi") tells the phone
// which blocks of a book file hold a word, so an offline search inflates only
// those blocks and verifies them with the matcher.
//
// Layout: "SFI1", the header's length (uint32, little-endian), the header
// (JSON), then the data, uncompressed so that a lookup reads only what it needs.
// Per text, the data holds:
//   - the book's distinct words as hashes (Hash: FNV-1a 64, then mixed),
//     keeping the top Bits bits (⌈log₂ words⌉ + 8, so about 1 in 256 lookups of
//     an absent word finds a false match), sorted, merged when two collide;
//   - Skip: per group of SkipEvery hashes, the group's first hash (uint64), the
//     bit offset of its codes in Hashes and the bit offset of its first word's
//     postings in Postings (uint32 each), little-endian;
//   - Hashes: per group, the gaps from the group's first hash (0 for the first),
//     Golomb–Rice coded with parameter RiceK;
//   - Postings: per word, its number of blocks (Elias gamma), its first block in
//     ⌈log₂ Blocks⌉ bits (none for a book of one block), then the gaps to the
//     next blocks (Elias gamma). Blocks are the book file's Text.Blocks.
//
// Bit streams are most significant bit first. Most words of a book are in one
// or two blocks, so a posting is usually a few bits: byte-sized uvarints made
// the postings three quarters of the file.
//
// Like a book file, an index holds nothing build-specific: it changes only with
// its book's text or the normaliser (search.NormalizeVersion).

const (
	IndexMagic  = "SFI1"
	IndexFormat = 2
	SkipEvery   = 256
	RiceK       = 8
	skipSize    = 16
)

// IndexHeader describes an index file.
type IndexHeader struct {
	Format int         `json:"format"`
	Book   string      `json:"book"`
	SFB    string      `json:"sfb"`  // the book file whose blocks it lists
	Norm   int         `json:"norm"` // search.NormalizeVersion
	Texts  []IndexText `json:"texts"`
}

// IndexText is the index of one text (language) of the book file.
type IndexText struct {
	Lang     string `json:"lang"`
	Words    int    `json:"words"`
	Bits     int    `json:"bits"`
	Blocks   int    `json:"blocks"` // the text's blocks in the book file
	Skip     Span   `json:"skip"`
	Hashes   Span   `json:"hashes"`
	Postings Span   `json:"postings"`
}

// Hash is FNV-1a 64 of a normalised word (its UTF-8 bytes), mixed by
// murmur3's 64-bit finaliser: FNV alone leaves the top bits, which the index
// keeps, nearly equal for short words that differ only at the end.
func Hash(word string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(word); i++ {
		h ^= uint64(word[i])
		h *= 1099511628211
	}
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

// hashBits is how many hash bits an index of n words keeps.
func hashBits(n int) int {
	return min(56, max(8, bits.Len(uint(max(n-1, 1)))+8))
}

// WriteIndex writes the index of book file h (named sfb) to w; lines(lang)
// returns the text's lines, one per slot, each ending in '\n', as stored.
func WriteIndex(w io.Writer, h Header, sfb string, lines func(lang string) []byte) error {
	ih := IndexHeader{Format: IndexFormat, Book: h.Book, SFB: sfb, Norm: search.NormalizeVersion, Texts: []IndexText{}}
	var data bytes.Buffer
	for _, t := range h.Texts {
		all := lines(t.Lang)
		// word -> its blocks, ascending
		words := map[string][]int{}
		slot := 0
		for len(all) > 0 {
			i := bytes.IndexByte(all, '\n')
			blk := sort.Search(len(t.Blocks), func(k int) bool { return t.Blocks[k][0] > int64(slot) }) - 1
			for _, w := range search.Tokens(string(all[:i])) {
				if b := words[w]; len(b) == 0 || b[len(b)-1] != blk {
					words[w] = append(b, blk)
				}
			}
			all = all[i+1:]
			slot++
		}
		it, err := writeText(&data, t.Lang, len(t.Blocks), words)
		if err != nil {
			return fmt.Errorf("%s %s: %w", h.Book, t.Lang, err)
		}
		ih.Texts = append(ih.Texts, it)
	}
	hj, err := json.Marshal(ih)
	if err != nil {
		return err
	}
	var pre [8]byte
	copy(pre[:], IndexMagic)
	binary.LittleEndian.PutUint32(pre[4:], uint32(len(hj)))
	for _, p := range [][]byte{pre[:], hj, data.Bytes()} {
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	return nil
}

type entry struct {
	h      uint64
	blocks []int
}

func writeText(data *bytes.Buffer, lang string, blocks int, words map[string][]int) (IndexText, error) {
	it := IndexText{Lang: lang, Bits: hashBits(len(words)), Blocks: blocks}
	width := bits.Len(uint(max(blocks-1, 0)))
	var es []entry
	for w, b := range words {
		es = append(es, entry{Hash(w) >> (64 - it.Bits), b})
	}
	slices.SortFunc(es, func(a, b entry) int {
		if a.h != b.h {
			if a.h < b.h {
				return -1
			}
			return 1
		}
		return slices.Compare(a.blocks, b.blocks)
	})
	// Merge colliding hashes: the union of their blocks.
	merged := es[:0]
	for _, e := range es {
		if n := len(merged); n > 0 && merged[n-1].h == e.h {
			u := append(slices.Clone(merged[n-1].blocks), e.blocks...)
			slices.Sort(u)
			merged[n-1].blocks = slices.Compact(u)
			continue
		}
		merged = append(merged, e)
	}
	es = merged
	it.Words = len(es)

	var skip []byte
	var bw, pw bitWriter
	for i, e := range es {
		if i%SkipEvery == 0 {
			if bw.n > 1<<32-1 || pw.n > 1<<32-1 {
				return it, errors.New("index too large")
			}
			skip = binary.LittleEndian.AppendUint64(skip, e.h)
			skip = binary.LittleEndian.AppendUint32(skip, uint32(bw.n))
			skip = binary.LittleEndian.AppendUint32(skip, uint32(pw.n))
			bw.rice(0)
		} else {
			bw.rice(e.h - es[i-1].h)
		}
		assert.That(len(e.blocks) > 0 && e.blocks[len(e.blocks)-1] < max(blocks, 1) && slices.IsSorted(e.blocks), "a word's blocks %v of %d", e.blocks, blocks)
		assert.That(i == 0 || es[i-1].h < e.h, "hashes out of order at word %d", i)
		pw.gamma(uint64(len(e.blocks)))
		pw.fixed(uint64(e.blocks[0]), width)
		for j := 1; j < len(e.blocks); j++ {
			pw.gamma(uint64(e.blocks[j] - e.blocks[j-1]))
		}
	}
	put := func(p []byte) Span {
		s := Span{Off: int64(data.Len()), Len: int64(len(p))}
		data.Write(p)
		return s
	}
	it.Skip = put(skip)
	it.Hashes = put(bw.bytes())
	it.Postings = put(pw.bytes())
	return it, nil
}

type bitWriter struct {
	buf []byte
	n   int // bits written
}

func (w *bitWriter) bit(b uint64) {
	if w.n%8 == 0 {
		w.buf = append(w.buf, 0)
	}
	if b != 0 {
		w.buf[w.n/8] |= 0x80 >> (w.n % 8)
	}
	w.n++
}

// rice writes x Golomb–Rice coded: x>>RiceK in unary (ones, then a zero),
// then the low RiceK bits.
func (w *bitWriter) rice(x uint64) {
	for q := x >> RiceK; q > 0; q-- {
		w.bit(1)
	}
	w.bit(0)
	for i := RiceK - 1; i >= 0; i-- {
		w.bit(x >> i & 1)
	}
}

// gamma writes x ≥ 1 Elias-gamma coded: as many zeros as x has bits after
// the first, then x's bits.
func (w *bitWriter) gamma(x uint64) {
	n := bits.Len64(x)
	for range n - 1 {
		w.bit(0)
	}
	w.fixed(x, n)
}

// fixed writes the low n bits of x.
func (w *bitWriter) fixed(x uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		w.bit(x >> i & 1)
	}
}

func (w *bitWriter) bytes() []byte { return w.buf }

// Index is an opened index file.
type Index struct {
	Header IndexHeader
	data   []byte
}

// OpenIndex parses an index file.
func OpenIndex(b []byte) (*Index, error) {
	if len(b) < 8 || string(b[:4]) != IndexMagic {
		return nil, errors.New("not an index file")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	if 8+n > len(b) {
		return nil, errors.New("truncated index header")
	}
	ix := &Index{data: b[8+n:]}
	if err := json.Unmarshal(b[8:8+n], &ix.Header); err != nil {
		return nil, err
	}
	if ix.Header.Format != IndexFormat {
		return nil, fmt.Errorf("index format %d", ix.Header.Format)
	}
	return ix, nil
}

// Blocks returns the blocks of the lang text that may hold word (a normalised
// token): every block that does, and rarely one that doesn't (a hash match).
func (ix *Index) Blocks(lang, word string) []int {
	var t *IndexText
	for i := range ix.Header.Texts {
		if ix.Header.Texts[i].Lang == lang {
			t = &ix.Header.Texts[i]
		}
	}
	if t == nil || t.Words == 0 {
		return nil
	}
	h := Hash(word) >> (64 - t.Bits)
	skip := ix.data[t.Skip.Off : t.Skip.Off+t.Skip.Len]
	groups := len(skip) / skipSize
	first := func(g int) uint64 { return binary.LittleEndian.Uint64(skip[g*skipSize:]) }
	g := sort.Search(groups, func(g int) bool { return first(g) > h }) - 1
	if g < 0 {
		return nil
	}
	r := bitReader{buf: ix.data[t.Hashes.Off : t.Hashes.Off+t.Hashes.Len], n: int(binary.LittleEndian.Uint32(skip[g*skipSize+8:]))}
	words := min(SkipEvery, t.Words-g*SkipEvery)
	cur, j := first(g), -1
	for k := range words {
		cur += r.rice()
		if cur == h {
			j = k
			break
		}
		if cur > h {
			return nil
		}
	}
	if j < 0 {
		return nil
	}
	p := bitReader{buf: ix.data[t.Postings.Off : t.Postings.Off+t.Postings.Len], n: int(binary.LittleEndian.Uint32(skip[g*skipSize+12:]))}
	width := bits.Len(uint(max(t.Blocks-1, 0)))
	for range j {
		n := p.gamma()
		p.n += width
		for range n - 1 {
			p.gamma()
		}
	}
	out := make([]int, p.gamma())
	out[0] = int(p.fixed(width))
	for i := 1; i < len(out); i++ {
		out[i] = out[i-1] + int(p.gamma())
	}
	return out
}

type bitReader struct {
	buf []byte
	n   int
}

func (r *bitReader) bit() uint64 {
	b := uint64(r.buf[r.n/8]>>(7-r.n%8)) & 1
	r.n++
	return b
}

func (r *bitReader) gamma() uint64 {
	n := 0
	for r.bit() == 0 {
		n++
	}
	return 1<<n | r.fixed(n)
}

func (r *bitReader) fixed(n int) uint64 {
	var x uint64
	for range n {
		x = x<<1 | r.bit()
	}
	return x
}

func (r *bitReader) rice() uint64 {
	var q uint64
	for r.bit() == 1 {
		q++
	}
	x := q << RiceK
	for i := RiceK - 1; i >= 0; i-- {
		x |= r.bit() << i
	}
	return x
}

// Words lists the distinct words of a text in lines, for checks: every word
// must be found by Blocks.
func Words(lines []byte) []string {
	seen := map[string]bool{}
	for _, l := range strings.Split(string(lines), "\n") {
		for _, w := range search.Tokens(l) {
			seen[w] = true
		}
	}
	return slices.Sorted(func(yield func(string) bool) {
		for w := range seen {
			if !yield(w) {
				return
			}
		}
	})
}
