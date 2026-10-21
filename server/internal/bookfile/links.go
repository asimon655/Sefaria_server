package bookfile

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"sefaria/internal/catalog"
	"sefaria/internal/links"
)

// The library links file (SERVER_SPEC §7a): every book's link records, plus the
// little the phone needs to show them without the target books downloaded: a
// short entry per book (titles, categories, dependence and schema, to format
// refs) and the top TOC categories. One file for the whole library: a link joins
// two books, so keeping links out of the book files lets those stay unchanged
// when another book adds links to them.
//
// Like a book file it holds nothing build-specific (no build id), so it keeps its
// name until some link changes.
//
// Layout: "SFL1", the header's length (uint32, little-endian), the header (JSON),
// then the data. A book's records are zlib-compressed columns of uvarints, in
// links.bin order (by source start): source start (as the difference from the
// previous record's), source length, target book (index into the header's books),
// target start, target length, type (with links.bin's coarse flags).

const LinksMagic = "SFL1"

type LinksHeader struct {
	Format     int         `json:"format"`
	LinkTypes  []string    `json:"link_types"`
	Categories []Category  `json:"categories"` // top TOC categories, in TOC order
	Books      []LinksBook `json:"books"`      // catalog order
}

type Category struct {
	En string `json:"en"`
	He string `json:"he"`
}

type LinksBook struct {
	Title string `json:"title"`
	File  string `json:"file"` // the book file these records were built against (Entry.File)
	Meta  Span   `json:"meta"` // BookMeta, zlib-compressed JSON
	Links Span   `json:"links"`
	N     int    `json:"n"` // records
}

// BookMeta is what the phone needs of a book it may not have downloaded: enough
// to group its links and to format refs into it.
type BookMeta struct {
	Title           string        `json:"title"`
	He              string        `json:"he"`
	Categories      []string      `json:"categories"`
	Dependence      string        `json:"dependence,omitempty"`
	BaseTextTitles  []string      `json:"base_text_titles,omitempty"`
	CollectiveTitle string        `json:"collective_title,omitempty"`
	Root            *catalog.Node `json:"schema"`
	Slots           int           `json:"slots"`
}

// WriteLinks writes the links file of a catalog to w: recs(b) gives book b's
// records, files[i] the file name of book i.
func WriteLinks(w io.Writer, cat *catalog.Catalog, cats []Category, files []string, recs func(*catalog.Book) []links.Rec) error {
	h := LinksHeader{Format: Format, LinkTypes: cat.LinkTypes, Categories: cats, Books: make([]LinksBook, len(cat.Books))}
	var data bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&data, zlib.BestCompression)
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
	for i, b := range cat.Books {
		m, err := json.Marshal(BookMeta{b.Title, b.He, b.Categories, b.Dependence, b.BaseTextTitles, b.CollectiveTitle, b.Root, b.Slots})
		if err != nil {
			return err
		}
		lb := LinksBook{Title: b.Title, File: files[i]}
		if lb.Meta, err = put(m); err != nil {
			return err
		}
		rs := recs(b)
		lb.N = len(rs)
		if lb.Links, err = put(encodeRecs(rs)); err != nil {
			return err
		}
		h.Books[i] = lb
	}
	hj, err := json.Marshal(h)
	if err != nil {
		return err
	}
	var pre [8]byte
	copy(pre[:], LinksMagic)
	binary.LittleEndian.PutUint32(pre[4:], uint32(len(hj)))
	for _, p := range [][]byte{pre[:], hj, data.Bytes()} {
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	return nil
}

func encodeRecs(rs []links.Rec) []byte {
	var out []byte
	col := func(f func(i int, r links.Rec) uint32) {
		for i, r := range rs {
			out = binary.AppendUvarint(out, uint64(f(i, r)))
		}
	}
	col(func(i int, r links.Rec) uint32 {
		if i == 0 {
			return r.SrcStart
		}
		return r.SrcStart - rs[i-1].SrcStart
	})
	col(func(_ int, r links.Rec) uint32 { return r.SrcEnd - r.SrcStart })
	col(func(_ int, r links.Rec) uint32 { return r.DstBook })
	col(func(_ int, r links.Rec) uint32 { return r.DstStart })
	col(func(_ int, r links.Rec) uint32 { return r.DstEnd - r.DstStart })
	col(func(_ int, r links.Rec) uint32 { return r.Type })
	return out
}

// Links is an opened links file.
type Links struct {
	LinksHeader
	data []byte
}

func OpenLinks(b []byte) (*Links, error) {
	if len(b) < 8 || string(b[:4]) != LinksMagic {
		return nil, errors.New("not a links file")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	if 8+n > len(b) {
		return nil, errors.New("truncated header")
	}
	l := &Links{data: b[8+n:]}
	if err := json.Unmarshal(b[8:8+n], &l.LinksHeader); err != nil {
		return nil, err
	}
	if l.Format != Format {
		return nil, fmt.Errorf("format %d, want %d", l.Format, Format)
	}
	return l, nil
}

func (l *Links) inflate(s Span) ([]byte, error) {
	if s.Off < 0 || s.Len < 0 || s.Off+s.Len > int64(len(l.data)) {
		return nil, errors.New("span out of range")
	}
	zr, err := zlib.NewReader(bytes.NewReader(l.data[s.Off : s.Off+s.Len]))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// Meta returns book i's BookMeta JSON.
func (l *Links) Meta(i int) ([]byte, error) { return l.inflate(l.Books[i].Meta) }

// Records returns book i's records.
func (l *Links) Records(i int) ([]links.Rec, error) {
	p, err := l.inflate(l.Books[i].Links)
	if err != nil {
		return nil, err
	}
	n := l.Books[i].N
	rs := make([]links.Rec, n)
	r := bytes.NewReader(p)
	for c := range 6 {
		for j := range rs {
			v, err := binary.ReadUvarint(r)
			if err != nil {
				return nil, fmt.Errorf("records of %s: %w", l.Books[i].Title, err)
			}
			x := uint32(v)
			switch c {
			case 0:
				if j > 0 {
					x += rs[j-1].SrcStart
				}
				rs[j].SrcStart = x
			case 1:
				rs[j].SrcEnd = rs[j].SrcStart + x
			case 2:
				rs[j].DstBook = x
			case 3:
				rs[j].DstStart = x
			case 4:
				rs[j].DstEnd = rs[j].DstStart + x
			case 5:
				rs[j].Type = x
			}
		}
	}
	return rs, nil
}
