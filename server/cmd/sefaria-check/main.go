// Command sefaria-check validates a corpus build: structural invariants and
// golden refs with known content. It exits non-zero on any failure.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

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
