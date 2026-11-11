package bookfile

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/links"
	"sefaria/internal/search"
)

// Manifest is library/manifest.json, written by BuildLibrary and served as /v1/library.
type Manifest struct {
	Format  int    `json:"format"`
	BuildID string `json:"build_id"`
	// search.NormalizeVersion of the index files and the word filters: an app
	// with another normaliser can't use them, and so doesn't download them.
	Norm  int     `json:"norm"`
	Dict  Entry   `json:"dict"`
	Books []Entry `json:"books"`
	Links *Entry  `json:"links,omitempty"` // builds with links
	Forms *Entry  `json:"forms,omitempty"` // the Hebrew forms table (hebrew_forms.tsv, zlib), builds with one
	// The word filters (.sfw) of every book, an optional download that lets an
	// offline search skip books that lack a query word.
	Filters *Entry `json:"filters,omitempty"`
}

// Entry is a file in library/, served as /v1/library/<file>. Its name is its
// sha256 and an extension, so the name is also the checksum.
type Entry struct {
	Book  string `json:"book,omitempty"`
	He    string `json:"he,omitempty"`
	File  string `json:"file"`
	Bytes int64  `json:"bytes"`
	// A book's index file (.sfi), listing the blocks of File that hold each word.
	Index      string `json:"index,omitempty"`
	IndexBytes int64  `json:"index_bytes,omitempty"`
}

// SHA256 is the file's checksum, from its name.
func (e Entry) SHA256() string { return strings.TrimSuffix(e.File, filepath.Ext(e.File)) }

// BuildLibrary writes the library of corpus c into dir: the dictionary, a book
// file and an index file per book, the links file (if c has links), the
// Hebrew forms table (if c has hebrew_forms.tsv), the word filters and
// manifest.json. meta(b) is
// book b's metadata (the /v1/books response). Files of earlier runs that are no
// longer listed are removed.
func BuildLibrary(c *corpus.Corpus, dir string, dict []byte, block, workers int, meta func(*catalog.Book) ([]byte, error)) (*Manifest, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	m := &Manifest{Format: Format, BuildID: c.Catalog.BuildID, Norm: search.NormalizeVersion, Books: make([]Entry, len(c.Catalog.Books))}
	var err error
	if m.Dict, err = store(dir, dict, ".dict"); err != nil {
		return nil, err
	}

	jobs := make(chan int)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if err := buildBook(c, dir, dict, block, meta, m, i); err != nil {
					errs <- err
					for range jobs { // drain
					}
					return
				}
			}
		}()
	}
	for i := range c.Catalog.Books {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return nil, err
	}

	if c.Links != nil {
		cats, err := topCategories(filepath.Join(c.Dir, "toc.json"))
		if err != nil {
			return nil, err
		}
		files := make([]string, len(m.Books))
		for i, e := range m.Books {
			files[i] = e.File
		}
		recs := func(b *catalog.Book) []links.Rec {
			rs := make([]links.Rec, b.LinksN)
			for i := range rs {
				rs[i] = c.Links.At(b.LinksOff + i)
			}
			return rs
		}
		var buf bytes.Buffer
		if err := WriteLinks(&buf, c.Catalog, cats, files, recs); err != nil {
			return nil, err
		}
		e, err := store(dir, buf.Bytes(), ".sfl")
		if err != nil {
			return nil, err
		}
		m.Links = &e
	}

	if forms, err := os.ReadFile(filepath.Join(c.Dir, "hebrew_forms.tsv")); err == nil {
		var buf bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
		zw.Write(forms)
		if err := zw.Close(); err != nil {
			return nil, err
		}
		e, err := store(dir, buf.Bytes(), ".sff")
		if err != nil {
			return nil, err
		}
		m.Forms = &e
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	// No group filters: the whole pass over a full library takes tens of
	// microseconds, and groups made the file 10-50% larger.
	fe, err := BuildFilters(dir, m, dict, 0, workers)
	if err != nil {
		return nil, err
	}
	m.Filters = &fe

	keep := map[string]bool{m.Dict.File: true, "manifest.json": true}
	for _, e := range []*Entry{m.Links, m.Forms, m.Filters} {
		if e != nil {
			keep[e.File] = true
		}
	}
	for _, e := range m.Books {
		keep[e.File] = true
		keep[e.Index] = true
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if !keep[n.Name()] {
			if err := os.Remove(filepath.Join(dir, n.Name())); err != nil {
				return nil, err
			}
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	// written whole or not at all: a reader never sees half a listing
	tmp := filepath.Join(dir, "manifest.json.tmp")
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return nil, err
	}
	return m, os.Rename(tmp, filepath.Join(dir, "manifest.json"))
}

func buildBook(c *corpus.Corpus, dir string, dict []byte, block int, meta func(*catalog.Book) ([]byte, error), m *Manifest, i int) error {
	b := c.Catalog.Books[i]
	mj, err := meta(b)
	if err != nil {
		return fmt.Errorf("%s: %w", b.Title, err)
	}
	var buf bytes.Buffer
	lines := func(v *catalog.Version) []byte { return c.Lines(v, 0, b.Slots) }
	if err := Write(&buf, b, mj, lines, dict, block); err != nil {
		return err
	}
	e, err := store(dir, buf.Bytes(), ".sfb")
	if err != nil {
		return err
	}
	f, err := Open(buf.Bytes(), dict)
	if err != nil {
		return err
	}
	var ib bytes.Buffer
	text := func(lang string) []byte { return lines(b.DefaultVersion(lang)) }
	if err := WriteIndex(&ib, f.Header, e.File, text); err != nil {
		return err
	}
	ie, err := store(dir, ib.Bytes(), ".sfi")
	if err != nil {
		return err
	}
	e.Book, e.He, e.Index, e.IndexBytes = b.Title, b.He, ie.File, ie.Bytes
	m.Books[i] = e
	return nil
}

// store writes p as <dir>/<sha256><ext> unless it is already there.
func store(dir string, p []byte, ext string) (Entry, error) {
	sum := sha256.Sum256(p)
	h := hex.EncodeToString(sum[:])
	e := Entry{File: h + ext, Bytes: int64(len(p))}
	path := filepath.Join(dir, e.File)
	if st, err := os.Stat(path); err == nil && st.Size() == e.Bytes {
		return e, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, p, 0o644); err != nil {
		return e, err
	}
	return e, os.Rename(tmp, path)
}

func topCategories(tocPath string) ([]Category, error) {
	b, err := os.ReadFile(tocPath)
	if err != nil {
		return nil, err
	}
	var t struct {
		Tree []Category `json:"tree"`
	}
	return t.Tree, json.Unmarshal(b, &t)
}
