// The check step (formerly sefaria-check): structural invariants, golden refs
// with known content, and every library file read back. Failures are printed.
package main

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"sefaria/internal/bookfile"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/hebrew"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

type golden struct {
	ref      string
	lang     string
	segments int    // expected segment count (0 = don't check)
	contains string // substring of the joined text (Hebrew compared without marks)
}

var goldens = []golden{
	{"Genesis 1", "he", 31, "בראשית ברא אלהים"},
	{"Genesis 1:30-2:3", "he", 5, ""},
	{"Genesis 1:1", "en", 1, "heaven and earth"}, // not "beginning": that was in a footnote, which the build drops
	{"Exodus 1:1", "he", 1, "ואלה שמות"},
	{"Berakhot 2a", "he", 0, "מאימתי"},
	{"Berakhot 2a:1-2b:3", "he", 0, ""},
	{"Shulchan Arukh, Orach Chayim 1:1", "he", 1, "יתגבר"},
	{"Rashi on Genesis 1:1:1", "he", 1, "בראשית"},
	{"Pesach Haggadah, Kadesh 1", "he", 1, ""},
	{"Ohr LaYesharim on Jerusalem Talmud Yoma 8:7:1", "he", 1, "אחטא ואשוב"},
	{"Mishneh Torah, Foundations of the Torah 1:1", "he", 1, "יסוד היסודות"},
}

// checkBuild validates the build in dir and returns the number of failures.
func checkBuild(dir string) int {
	c, err := corpus.Open(dir)
	if err != nil {
		fmt.Println("FAIL", err)
		return 1
	}
	fails := 0
	fail := func(format string, args ...any) {
		fails++
		fmt.Printf("FAIL "+format+"\n", args...)
	}

	// Invariants.
	for _, b := range c.Catalog.Books {
		if strings.Contains(strings.ToLower(ref.Ref{Book: b, Node: b.Root}.URL()), "default") {
			fail("%s: 'default' in ref", b.Title)
		}
		hasDefault := false
		for _, v := range b.Versions {
			hasDefault = hasDefault || v.Default
			lines := c.Lines(v, 0, b.Slots)
			if n := strings.Count(string(lines), "\n"); n != b.Slots {
				fail("%s / %s: %d lines, want %d slots", b.Title, v.Title, n, b.Slots)
			}
		}
		if !hasDefault {
			fail("%s: no default version", b.Title)
		}
	}

	// Golden refs, compared as plain text (skipped when the book is not in this build, e.g. a dev subset).
	for _, g := range goldens {
		r, err := ref.Parse(c.Catalog, g.ref)
		if errors.Is(err, ref.ErrUnknownTitle) {
			fmt.Printf("skip %s (book not in build)\n", g.ref)
			continue
		} else if err != nil {
			fail("%s: %v", g.ref, err)
			continue
		}
		start, end, err := r.Slots()
		if err != nil {
			fail("%s: %v", g.ref, err)
			continue
		}
		v := r.Book.DefaultVersion(g.lang)
		if v == nil {
			fail("%s: no default %s version", g.ref, g.lang)
			continue
		}
		segs := c.Segments(v, start, end)
		text := hebrew.StripMarks(stripTags(strings.Join(segs, " ")))
		switch {
		case g.segments > 0 && len(segs) != g.segments:
			fail("%s: %d segments, want %d", g.ref, len(segs), g.segments)
		case strings.TrimSpace(text) == "":
			fail("%s: empty text", g.ref)
		case g.contains != "" && !strings.Contains(text, g.contains):
			fail("%s: text does not contain %q: %.120s", g.ref, g.contains, text)
		default:
			fmt.Printf("ok   %-48s %s  %d segs  [%s]\n", g.ref, r.URL(), len(segs), trim(v.Title, 40))
		}
	}
	checkLibrary(c, fail)
	books, versions := len(c.Catalog.Books), 0
	for _, b := range c.Catalog.Books {
		versions += len(b.Versions)
	}
	fmt.Printf("\nbuild %s: %d books, %d versions, %d failures\n", c.Catalog.BuildID, books, versions, fails)
	return fails
}

func trim(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// stripTags removes HTML tags.
func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// checkLibrary reads every library book file back (when the build has them) and
// compares it with the corpus: checksum, metadata present, every default line.
func checkLibrary(c *corpus.Corpus, fail func(string, ...any)) {
	dir := filepath.Join(c.Dir, "library")
	mb, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		fmt.Println("skip library (no library/manifest.json)")
		return
	}
	var m bookfile.Manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		fail("library manifest: %v", err)
		return
	}
	if m.BuildID != c.Catalog.BuildID || len(m.Books) != len(c.Catalog.Books) {
		fail("library manifest: build %s with %d books, want %s with %d", m.BuildID, len(m.Books), c.Catalog.BuildID, len(c.Catalog.Books))
		return
	}
	dict, err := os.ReadFile(filepath.Join(dir, m.Dict.File))
	if err != nil {
		fail("library dictionary: %v", err)
		return
	}
	var filters *bookfile.Filters
	if m.Filters == nil {
		fail("library: no word filter file")
	} else if fb, err := os.ReadFile(filepath.Join(dir, m.Filters.File)); err != nil {
		fail("library filters: %v", err)
	} else if filters, err = bookfile.OpenFilters(fb); err != nil {
		fail("library filters: %v", err)
	} else if len(filters.Books) != len(m.Books) {
		fail("library filters: %d books, want %d", len(filters.Books), len(m.Books))
		filters = nil
	}
	var size, raw, indexBytes int64
	var inflate time.Duration
	for i, e := range m.Books {
		b := c.Catalog.Books[i]
		p, err := os.ReadFile(filepath.Join(dir, e.File))
		if err != nil {
			fail("library %s: %v", b.Title, err)
			continue
		}
		size += int64(len(p))
		if sum := sha256.Sum256(p); hex.EncodeToString(sum[:]) != e.SHA256() || e.Book != b.Title {
			fail("library %s: checksum or title mismatch", b.Title)
			continue
		}
		f, err := bookfile.Open(p, dict)
		if err != nil {
			fail("library %s: %v", b.Title, err)
			continue
		}
		if meta, err := f.Meta(); err != nil || !json.Valid(meta) {
			fail("library %s: metadata: %v", b.Title, err)
		}
		for _, lang := range []string{"he", "en"} {
			v := b.DefaultVersion(lang)
			if v == nil {
				continue
			}
			t := time.Now()
			segs, err := f.Segments(lang, 0, b.Slots)
			inflate += time.Since(t)
			want := c.Lines(v, 0, b.Slots)
			raw += int64(len(want))
			if err != nil || len(segs) != b.Slots || strings.Join(segs, "\n")+"\n" != string(want) {
				fail("library %s %s: text differs from the corpus (%v)", b.Title, lang, err)
			}
		}
		indexBytes += checkIndex(dir, e, f, c, b, fail)
		if filters != nil {
			checkFilter(filters, i, e, f, fail)
		}
	}
	if filters != nil {
		fmt.Printf("ok   library filters: %.1f MB\n", float64(m.Filters.Bytes)/1e6)
	}
	if m.Forms != nil {
		want, err := os.ReadFile(filepath.Join(c.Dir, "hebrew_forms.tsv"))
		zb, err2 := os.ReadFile(filepath.Join(dir, m.Forms.File))
		if err != nil || err2 != nil {
			fail("library forms: %v %v", err, err2)
		} else if zr, err := zlib.NewReader(bytes.NewReader(zb)); err != nil {
			fail("library forms: %v", err)
		} else if got, err := io.ReadAll(zr); err != nil || string(got) != string(want) {
			fail("library forms: differs from hebrew_forms.tsv (%v)", err)
		} else {
			fmt.Printf("ok   library forms: %.1f MB (%.1f MB inflated)\n", float64(len(zb))/1e6, float64(len(got))/1e6)
		}
	}
	if m.Links == nil {
		if c.Links != nil {
			fail("library: no links file, but the build has links")
		}
	} else if lb, err := os.ReadFile(filepath.Join(dir, m.Links.File)); err != nil {
		fail("library links: %v", err)
	} else if l, err := bookfile.OpenLinks(lb); err != nil {
		fail("library links: %v", err)
	} else {
		recs := 0
		for i, b := range c.Catalog.Books {
			rs, err := l.Records(i)
			if err != nil || len(rs) != b.LinksN || l.Books[i].File != m.Books[i].File {
				fail("library links %s: %d records, want %d (%v)", b.Title, len(rs), b.LinksN, err)
				continue
			}
			for j, r := range rs {
				if r != c.Links.At(b.LinksOff+j) {
					fail("library links %s: record %d differs from links.bin", b.Title, j)
					break
				}
			}
			if _, err := l.Meta(i); err != nil {
				fail("library links %s: meta: %v", b.Title, err)
			}
			recs += len(rs)
		}
		fmt.Printf("ok   library links: %d records, %.1f MB\n", recs, float64(len(lb))/1e6)
	}
	fmt.Printf("ok   library: %d books, %.1f MB (%.1f%% of %.0f MB of text), inflated in %.1fs; index files %.1f MB (%.1f%% of the books)\n",
		len(m.Books), float64(size)/1e6, 100*float64(size)/float64(raw), float64(raw)/1e6, inflate.Seconds(),
		float64(indexBytes)/1e6, 100*float64(indexBytes)/float64(max(size, 1)))
}

// checkIndex checks a book's index file: its checksum, that it belongs to the
// book file, and that every word of every block is found in that block.
// It returns the file's size.
func checkIndex(dir string, e bookfile.Entry, f *bookfile.File, c *corpus.Corpus, b *catalog.Book, fail func(string, ...any)) int64 {
	if e.Index == "" {
		fail("library %s: no index file", b.Title)
		return 0
	}
	p, err := os.ReadFile(filepath.Join(dir, e.Index))
	if err != nil {
		fail("library %s: index: %v", b.Title, err)
		return 0
	}
	if sum := sha256.Sum256(p); hex.EncodeToString(sum[:]) != strings.TrimSuffix(e.Index, ".sfi") || int64(len(p)) != e.IndexBytes {
		fail("library %s: index checksum or size mismatch", b.Title)
		return int64(len(p))
	}
	ix, err := bookfile.OpenIndex(p)
	if err != nil || ix.Header.SFB != e.File || ix.Header.Norm != search.NormalizeVersion {
		fail("library %s: index header %+v (%v)", b.Title, ix, err)
		return int64(len(p))
	}
	for _, t := range f.Header.Texts {
		rest := c.Lines(b.DefaultVersion(t.Lang), 0, b.Slots)
		for k := range t.Blocks {
			end := b.Slots
			if k+1 < len(t.Blocks) {
				end = int(t.Blocks[k+1][0])
			}
			seen := map[string]bool{}
			for range end - int(t.Blocks[k][0]) {
				i := bytes.IndexByte(rest, '\n')
				for _, w := range search.Tokens(string(rest[:i])) {
					if seen[w] {
						continue
					}
					seen[w] = true
					if !slices.Contains(ix.Blocks(t.Lang, w), k) {
						fail("library %s %s: index misses %q in block %d", b.Title, t.Lang, w, k)
						return int64(len(p))
					}
				}
				rest = rest[i+1:]
			}
		}
	}
	return int64(len(p))
}

// checkFilter checks that book i's word filter is of its book file and holds
// every word of it.
func checkFilter(fs *bookfile.Filters, i int, e bookfile.Entry, f *bookfile.File, fail func(string, ...any)) {
	if fs.SFB[i] != e.File {
		fail("library filters %s: filter of %s, want %s", e.Book, fs.SFB[i], e.File)
		return
	}
	words, err := bookfile.BookWords(f)
	if err != nil {
		fail("library filters %s: %v", e.Book, err)
		return
	}
	for _, h := range words {
		if !fs.Books[i].Contains(h) {
			fail("library filters %s: a word missing from its filter", e.Book)
			return
		}
	}
}
