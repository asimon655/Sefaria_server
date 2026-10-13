// Command sefaria-check validates a corpus build: structural invariants and
// golden refs with known content. It exits non-zero on any failure.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sefaria/internal/bookfile"
	"sefaria/internal/corpus"
	"sefaria/internal/hebrew"
	"sefaria/internal/ref"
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
	{"Genesis 1:1", "en", 1, "beginning"},
	{"Exodus 1:1", "he", 1, "ואלה שמות"},
	{"Berakhot 2a", "he", 0, "מאימתי"},
	{"Berakhot 2a:1-2b:3", "he", 0, ""},
	{"Shulchan Arukh, Orach Chayim 1:1", "he", 1, "יתגבר"},
	{"Rashi on Genesis 1:1:1", "he", 1, "בראשית"},
	{"Pesach Haggadah, Kadesh 1", "he", 1, ""},
	{"Ohr LaYesharim on Jerusalem Talmud Yoma 8:7:1", "he", 1, "אחטא ואשוב"},
	{"Mishneh Torah, Foundations of the Torah 1:1", "he", 1, "יסוד היסודות"},
}

func main() {
	root := flag.String("corpus", "/Volumes/KINGSTON/sefaria_dev/corpus", "corpus root (uses CURRENT)")
	flag.Parse()
	c, err := corpus.OpenCurrent(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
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
	if fails > 0 {
		os.Exit(1)
	}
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
	var bytes, raw int64
	var inflate time.Duration
	for i, e := range m.Books {
		b := c.Catalog.Books[i]
		p, err := os.ReadFile(filepath.Join(dir, e.File))
		if err != nil {
			fail("library %s: %v", b.Title, err)
			continue
		}
		bytes += int64(len(p))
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
	fmt.Printf("ok   library: %d books, %.1f MB (%.1f%% of %.0f MB of text), inflated in %.1fs\n",
		len(m.Books), float64(bytes)/1e6, 100*float64(bytes)/float64(raw), float64(raw)/1e6, inflate.Seconds())
}
