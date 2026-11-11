// Package bookfile writes and reads library book files (docs/SERVER_SPEC.md §7):
// one file per book with its metadata and the text of its default versions, in
// zlib blocks compressed against one preset dictionary that the whole library
// shares. The phone keeps a file as downloaded and inflates one block (about
// 64 KB of text) to read a section.
//
// Layout: "SFB1", the header's length (uint32, little-endian), the header (JSON),
// then the data. Header offsets count from the start of the data.
//
// A file holds nothing build-specific, so a book whose text and metadata did not
// change has the same bytes, and so the same name (its sha256), in every build.
package bookfile

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
)

const (
	Magic  = "SFB1"
	Format = 1
	// Block is the default amount of text per block. Blocks end at line ends, so
	// a single longer segment gets a block of its own.
	Block = 64 << 10
	// DictSize is the preset dictionary's size: deflate looks back at most 32 KB.
	DictSize = 32 << 10
)

// Header describes a book file.
type Header struct {
	Format int    `json:"format"`
	Book   string `json:"book"`
	He     string `json:"he"`
	Dict   string `json:"dict"` // sha256 of the preset dictionary the blocks need
	Meta   Span   `json:"meta"` // the book's metadata (the /v1/books response), compressed like a block
	Texts  []Text `json:"texts"`
}

type Span struct {
	Off int64 `json:"off"`
	Len int64 `json:"len"`
}

// Text is one version's text: a line per slot, cut into blocks.
type Text struct {
	Lang    string `json:"lang"`
	Version int    `json:"version"`
	Slots   int    `json:"slots"`
	// Blocks are [first slot, offset, length]; a block inflates to the lines of
	// slots [first, the next block's first), each ending in '\n'.
	Blocks [][3]int64 `json:"blocks"`
}

// DictID names a dictionary by its content.
func DictID(dict []byte) string {
	h := sha256.Sum256(dict)
	return hex.EncodeToString(h[:])
}

// Write writes book b's file to w: meta is its metadata, lines(v) all lines of
// version v (one per slot, each ending in '\n'). Only the default versions are
// stored. The same input always gives the same bytes.
func Write(w io.Writer, b *catalog.Book, meta []byte, lines func(v *catalog.Version) []byte, dict []byte, block int) error {
	h := Header{Format: Format, Book: b.Title, He: b.He, Dict: DictID(dict), Texts: []Text{}}
	var data bytes.Buffer
	zw, err := zlib.NewWriterLevelDict(&data, zlib.BestCompression, dict)
	if err != nil {
		return err
	}
	put := func(p []byte) (Span, error) {
		s := Span{Off: int64(data.Len())}
		zw.Reset(&data)
		if _, err := zw.Write(p); err != nil {
			return s, err
		}
		if err := zw.Close(); err != nil {
			return s, err
		}
		s.Len = int64(data.Len()) - s.Off
		return s, nil
	}
	if h.Meta, err = put(meta); err != nil {
		return err
	}
	for _, lang := range []string{"he", "en"} {
		v := b.DefaultVersion(lang)
		if v == nil {
			continue
		}
		all := lines(v)
		if n := bytes.Count(all, []byte{'\n'}); n != b.Slots || (n > 0 && all[len(all)-1] != '\n') {
			return fmt.Errorf("%s %s: %d lines for %d slots", b.Title, lang, n, b.Slots)
		}
		t := Text{Lang: lang, Version: v.ID, Slots: b.Slots, Blocks: [][3]int64{}}
		for slot, rest := 0, all; len(rest) > 0; {
			n, cut := 0, 0 // lines and bytes in this block: whole lines up to block bytes, at least one
			for cut < len(rest) && (n == 0 || cut+bytes.IndexByte(rest[cut:], '\n')+1 <= block) {
				cut += bytes.IndexByte(rest[cut:], '\n') + 1
				n++
			}
			s, err := put(rest[:cut])
			if err != nil {
				return err
			}
			assert.That(n > 0 && rest[cut-1] == '\n', "%s %s: a block of %d lines that doesn't end at a line end", b.Title, lang, n)
			t.Blocks = append(t.Blocks, [3]int64{int64(slot), s.Off, s.Len})
			slot += n
			rest = rest[cut:]
		}
		h.Texts = append(h.Texts, t)
	}
	hj, err := json.Marshal(h)
	if err != nil {
		return err
	}
	var pre [8]byte
	copy(pre[:], Magic)
	binary.LittleEndian.PutUint32(pre[4:], uint32(len(hj)))
	for _, p := range [][]byte{pre[:], hj, data.Bytes()} {
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	return nil
}

// File is an opened book file.
type File struct {
	Header
	data []byte
	dict []byte
}

// Open reads a book file held in b; dict must be the dictionary it names.
func Open(b, dict []byte) (*File, error) {
	if len(b) < 8 || string(b[:4]) != Magic {
		return nil, errors.New("not a book file")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	if 8+n > len(b) {
		return nil, errors.New("truncated header")
	}
	f := &File{data: b[8+n:], dict: dict}
	if err := json.Unmarshal(b[8:8+n], &f.Header); err != nil {
		return nil, err
	}
	if f.Format != Format {
		return nil, fmt.Errorf("format %d, want %d", f.Format, Format)
	}
	if f.Dict != DictID(dict) {
		return nil, errors.New("wrong dictionary")
	}
	return f, nil
}

func (f *File) inflate(off, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off+n > int64(len(f.data)) {
		return nil, errors.New("block out of range")
	}
	zr, err := zlib.NewReaderDict(bytes.NewReader(f.data[off:off+n]), f.dict)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// Meta returns the book's metadata.
func (f *File) Meta() ([]byte, error) { return f.inflate(f.Header.Meta.Off, f.Header.Meta.Len) }

// Segments returns slots [start, end) of the default version in lang, or nil if
// the book has none.
func (f *File) Segments(lang string, start, end int) ([]string, error) {
	for _, t := range f.Texts {
		if t.Lang != lang {
			continue
		}
		if start < 0 || end > t.Slots || start > end {
			return nil, fmt.Errorf("slots [%d, %d) out of range", start, end)
		}
		out := make([]string, 0, end-start)
		for i, bl := range t.Blocks {
			first, next := int(bl[0]), t.Slots
			if i+1 < len(t.Blocks) {
				next = int(t.Blocks[i+1][0])
			}
			if next <= start || first >= end {
				continue
			}
			p, err := f.inflate(bl[1], bl[2])
			if err != nil {
				return nil, err
			}
			lines := strings.Split(strings.TrimSuffix(string(p), "\n"), "\n")
			assert.That(len(lines) == next-first, "%s %s block %d: %d lines for slots [%d, %d)", f.Book, lang, i, len(lines), first, next)
			out = append(out, lines[max(start-first, 0):min(end, next)-first]...)
		}
		return out, nil
	}
	return nil, nil
}
