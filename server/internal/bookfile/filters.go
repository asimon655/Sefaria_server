package bookfile

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"sefaria/internal/fuse"
	"sefaria/internal/search"
)

// A word filter file ("<sha256>.sfw", docs/SERVER_SPEC.md §7) lets an offline
// search skip the books that lack a query word without opening their index
// files. It holds a binary fuse filter (package fuse) per book of the library,
// of the Hash of each distinct word of the book's texts (both languages), and,
// when Group > 0, one per run of Group books in the manifest's order (the
// offline search order) of the words of all of them: a word its group's filter
// rules out is in none of those books.
//
// Layout, little-endian:
//   - "SFW1", then uint32s: FiltersFormat, search.NormalizeVersion, the number
//     of books, Group, the number of groups;
//   - a filterEntrySize-byte entry per book (in the manifest's order), then per
//     group: the book file's sha256 (32 bytes, zeros for a group), the filter's
//     seed (uint64), the offset of its fingerprints in the file, its segment
//     length and its segment count (uint32 each), 4 zero bytes;
//   - the fingerprints, fuse.Size(segment length, segment count) bytes a filter.
//
// A filter is good only for the book file it names: an app with an older file
// of a book must not skip that book on a filter's word (nor on its group's).
const (
	FiltersMagic    = "SFW1"
	FiltersFormat   = 1
	filtersHeader   = 24
	filterEntrySize = 56
)

// FilterSet is the word hashes of one book file, for WriteFilters.
type FilterSet struct {
	SFB   string   // the book file's name (its sha256 and ".sfb")
	Words []uint64 // Hash of its words, any order, duplicates allowed
}

// WriteFilters writes the filter file of books (in search order) to w; group
// is the number of books a group filter covers, 0 for none.
func WriteFilters(w io.Writer, books []FilterSet, group int) error {
	type built struct {
		sha [32]byte
		f   *fuse.Filter
	}
	var all []built
	for _, b := range books {
		var sha [32]byte
		if _, err := hex.Decode(sha[:], []byte(Entry{File: b.SFB}.SHA256())); err != nil {
			return fmt.Errorf("%s: %w", b.SFB, err)
		}
		f, err := fuse.New(b.Words)
		if err != nil {
			return fmt.Errorf("%s: %w", b.SFB, err)
		}
		all = append(all, built{sha, f})
	}
	groups := 0
	if group > 0 {
		for start := 0; start < len(books); start += group {
			var words []uint64
			for _, b := range books[start:min(start+group, len(books))] {
				words = append(words, b.Words...)
			}
			f, err := fuse.New(words)
			if err != nil {
				return fmt.Errorf("group %d: %w", groups, err)
			}
			all = append(all, built{f: f})
			groups++
		}
	}
	head := make([]byte, 0, filtersHeader+filterEntrySize*len(all))
	head = append(head, FiltersMagic...)
	for _, v := range []int{FiltersFormat, search.NormalizeVersion, len(books), group, groups} {
		head = binary.LittleEndian.AppendUint32(head, uint32(v))
	}
	off := cap(head)
	for _, b := range all {
		if off > 1<<32-1 {
			return errors.New("filter file too large")
		}
		head = append(head, b.sha[:]...)
		head = binary.LittleEndian.AppendUint64(head, b.f.Seed)
		head = binary.LittleEndian.AppendUint32(head, uint32(off))
		head = binary.LittleEndian.AppendUint32(head, b.f.SegmentLength)
		head = binary.LittleEndian.AppendUint32(head, b.f.SegmentCount)
		head = binary.LittleEndian.AppendUint32(head, 0)
		off += len(b.f.Fingerprints)
	}
	if _, err := w.Write(head); err != nil {
		return err
	}
	for _, b := range all {
		if _, err := w.Write(b.f.Fingerprints); err != nil {
			return err
		}
	}
	return nil
}

// Filters is an opened filter file; its filters' fingerprints are views of
// the bytes it was opened from.
type Filters struct {
	Norm   int
	Group  int
	SFB    []string // per book, the book file its filter is of
	Books  []fuse.Filter
	Groups []fuse.Filter // Groups[i] covers Books[i*Group : (i+1)*Group]
}

// OpenFilters parses a filter file held in b.
func OpenFilters(b []byte) (*Filters, error) {
	if len(b) < filtersHeader || string(b[:4]) != FiltersMagic {
		return nil, errors.New("not a filter file")
	}
	u := func(off int) int { return int(binary.LittleEndian.Uint32(b[off:])) }
	if u(4) != FiltersFormat {
		return nil, fmt.Errorf("filter file format %d", u(4))
	}
	fs := &Filters{Norm: u(8), Group: u(16)}
	books, groups := u(12), u(20)
	if filtersHeader+filterEntrySize*(books+groups) > len(b) {
		return nil, errors.New("truncated filter file")
	}
	for i := range books + groups {
		e := filtersHeader + filterEntrySize*i
		f := fuse.Filter{
			Seed:          binary.LittleEndian.Uint64(b[e+32:]),
			SegmentLength: uint32(u(e + 44)),
			SegmentCount:  uint32(u(e + 48)),
		}
		off, n := u(e+40), fuse.Size(f.SegmentLength, f.SegmentCount)
		if n > 0 && (f.SegmentLength&(f.SegmentLength-1) != 0 || off+n > len(b)) {
			return nil, fmt.Errorf("filter %d out of range", i)
		}
		f.Fingerprints = b[off : off+n : off+n]
		if i < books {
			fs.SFB = append(fs.SFB, hex.EncodeToString(b[e:e+32])+".sfb")
			fs.Books = append(fs.Books, f)
		} else {
			fs.Groups = append(fs.Groups, f)
		}
	}
	if fs.Group > 0 && len(fs.Groups) != (books+fs.Group-1)/fs.Group {
		return nil, errors.New("filter file: wrong number of groups")
	}
	return fs, nil
}

// BookWords returns the Hash of each distinct word of book file f's texts,
// sorted.
func BookWords(f *File) ([]uint64, error) {
	var hs []uint64
	for _, t := range f.Texts {
		segs, err := f.Segments(t.Lang, 0, t.Slots)
		if err != nil {
			return nil, err
		}
		for _, s := range segs {
			for _, w := range search.Tokens(s) {
				hs = append(hs, Hash(w))
			}
		}
	}
	slices.Sort(hs)
	return slices.Compact(hs), nil
}

// LibraryWords reads every book file of manifest m in dir (whose dictionary is
// dict) and returns their words, in the manifest's order, for WriteFilters.
func LibraryWords(dir string, m *Manifest, dict []byte, workers int) ([]FilterSet, error) {
	out := make([]FilterSet, len(m.Books))
	jobs := make(chan int)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				e := m.Books[i]
				words, err := func() ([]uint64, error) {
					b, err := os.ReadFile(filepath.Join(dir, e.File))
					if err != nil {
						return nil, err
					}
					f, err := Open(b, dict)
					if err != nil {
						return nil, err
					}
					return BookWords(f)
				}()
				if err != nil {
					errs <- fmt.Errorf("%s: %w", e.Book, err)
					for range jobs { // drain
					}
					return
				}
				out[i] = FilterSet{SFB: e.File, Words: words}
			}
		}()
	}
	for i := range m.Books {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return nil, err
	}
	return out, nil
}

// BuildFilters writes the filter file of the library in dir (manifest m,
// dictionary dict) with groups of group books, and returns its entry.
func BuildFilters(dir string, m *Manifest, dict []byte, group, workers int) (Entry, error) {
	sets, err := LibraryWords(dir, m, dict, workers)
	if err != nil {
		return Entry{}, err
	}
	var buf bytes.Buffer
	if err := WriteFilters(&buf, sets, group); err != nil {
		return Entry{}, err
	}
	return store(dir, buf.Bytes(), ".sfw")
}
