package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sefaria/internal/bookfile"
	"sefaria/internal/catalog"
	"sefaria/internal/ref"
)

// Library is a build's library directory as the phone holds it: book files
// in manifest order (the offline search order), read block by block.
type Library struct {
	Dir      string
	Catalog  *catalog.Catalog
	Books    []*Book
	Dict     []byte
	Forms    string // path of hebrew_forms.tsv
	Manifest bookfile.Manifest
}

type Book struct {
	Title string
	Cat   *catalog.Book
	File  *bookfile.File
	Bytes int64 // the .sfb's size
	Entry bookfile.Entry
	Texts map[string]*Text
}

// Text is one language's default version of a book: its blocks, inflated
// on demand (Lines), as the app reads them.
type Text struct {
	Book   *Book
	Lang   string
	Slots  int
	Blocks [][3]int64 // first slot, offset, length (in the book file)
	Raw    int64      // inflated bytes of the whole text
}

func OpenLibrary(build string) (*Library, error) {
	cat, err := catalog.Load(filepath.Join(build, "catalog.json"))
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(build, "library")
	var m bookfile.Manifest
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	dict, err := os.ReadFile(filepath.Join(dir, m.Dict.File))
	if err != nil {
		return nil, err
	}
	lib := &Library{Dir: dir, Catalog: cat, Dict: dict, Forms: filepath.Join(build, "hebrew_forms.tsv"), Manifest: m}
	for _, e := range m.Books {
		p, err := os.ReadFile(filepath.Join(dir, e.File))
		if err != nil {
			return nil, err
		}
		f, err := bookfile.Open(p, dict)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Book, err)
		}
		bk := &Book{Title: e.Book, Cat: cat.BookByTitle(e.Book), File: f, Bytes: e.Bytes, Entry: e, Texts: map[string]*Text{}}
		for _, t := range f.Texts {
			tx := &Text{Book: bk, Lang: t.Lang, Slots: t.Slots}
			for _, bl := range t.Blocks {
				tx.Blocks = append(tx.Blocks, [3]int64{bl[0], bl[1], bl[2]})
			}
			bk.Texts[t.Lang] = tx
		}
		lib.Books = append(lib.Books, bk)
	}
	return lib, nil
}

// First is the first slot of block i; End the slot after its last.
func (t *Text) First(i int) int { return int(t.Blocks[i][0]) }
func (t *Text) End(i int) int {
	if i+1 < len(t.Blocks) {
		return int(t.Blocks[i+1][0])
	}
	return t.Slots
}

// Lines inflates block i (one line per slot), as the phone does.
func (t *Text) Lines(i int) []string {
	segs, err := t.Book.File.Segments(t.Lang, t.First(i), t.End(i))
	if err != nil {
		panic(err)
	}
	return segs
}

// RefURL is the URL ref of a slot ("Genesis.1.1").
func (t *Text) RefURL(slot int) string { return ref.At(t.Book.Cat, slot).URL() }

// Covers reports whether a hit's URL ref is want or inside it (a section
// ref such as Eruvin.13b accepts any of its segments), as TestQueries does.
func Covers(want, got string) bool { return got == want || strings.HasPrefix(got, want+".") }
