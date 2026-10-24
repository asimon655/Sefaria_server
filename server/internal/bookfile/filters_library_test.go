package bookfile

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"sefaria/internal/fuse"
	"sefaria/internal/search"
)

// TestLibraryFilters measures word filters on a built library: set
// SEFARIA_LIBRARY to its directory (corpus/CURRENT/library). It checks that
// every book's filter holds every word of the book, then, for group sizes from
// none to 500, the file's size and what a whole-library filter pass costs per
// query: filter checks, the 4 KB pages of the file it reads (what a cold phone
// would page in), and the books it leaves for the index.
func TestLibraryFilters(t *testing.T) {
	dir := os.Getenv("SEFARIA_LIBRARY")
	if dir == "" {
		t.Skip("set SEFARIA_LIBRARY to a library directory")
	}
	mb, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatal(err)
	}
	dict, err := os.ReadFile(filepath.Join(dir, m.Dict.File))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	sets, err := LibraryWords(dir, &m, dict, runtime.NumCPU())
	if err != nil {
		t.Fatal(err)
	}
	words := 0
	for _, s := range sets {
		words += len(s.Words)
	}
	t.Logf("read %d books, %d distinct words a book summed, in %.1fs", len(sets), words, time.Since(start).Seconds())

	queries := libraryQueries(sets)
	groups := []int{0, 10, 25, 50, 100, 200, 500}
	type row struct {
		group                 int
		bytes                 int
		build                 time.Duration
		checks, pages, passed []int
		pass, first20         []time.Duration
	}
	var rows []row
	for _, g := range groups {
		start := time.Now()
		var buf bytes.Buffer
		if err := WriteFilters(&buf, sets, g); err != nil {
			t.Fatal(err)
		}
		r := row{group: g, bytes: buf.Len(), build: time.Since(start)}
		fs, err := OpenFilters(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if g == 0 {
			for i, s := range sets {
				for _, h := range s.Words {
					if !fs.Books[i].Contains(h) {
						t.Fatalf("%s: a word missing from its filter", m.Books[i].Book)
					}
				}
			}
		}
		for _, q := range queries {
			p := filterPass(fs, buf.Bytes(), q.hashes, -1)
			r.checks = append(r.checks, p.checks)
			r.pages = append(r.pages, p.pages)
			r.passed = append(r.passed, len(p.passed))
			for _, b := range q.truth {
				if !slices.Contains(p.passed, b) {
					t.Fatalf("group %d, %s: book %d holds the words but was skipped", g, q.name, b)
				}
			}
			r.pass = append(r.pass, timed(func() { filterPass(fs, nil, q.hashes, -1) }))
			r.first20 = append(r.first20, timed(func() { filterPass(fs, nil, q.hashes, 20) }))
		}
		rows = append(rows, r)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "\nfile size:\n")
	for _, r := range rows {
		fmt.Fprintf(&out, "  group %3d: %5.1f MB, built in %.1fs\n", r.group, float64(r.bytes)/1e6, r.build.Seconds())
	}
	for qi, q := range queries {
		fmt.Fprintf(&out, "\n%s: %d words, in %d books (%s)\n", q.name, len(q.hashes), len(q.truth), q.show)
		fmt.Fprintf(&out, "  group  checks  pages  passed  whole pass  first 20 passed\n")
		for _, r := range rows {
			fmt.Fprintf(&out, "  %5d  %6d  %5d  %6d  %8.0fµs  %8.0fµs\n", r.group, r.checks[qi], r.pages[qi], r.passed[qi],
				float64(r.pass[qi].Nanoseconds())/1e3, float64(r.first20[qi].Nanoseconds())/1e3)
		}
	}
	t.Log(out.String())

	// What the filters spare: opening and looking up the index of every book
	// (today) against only the books that pass.
	{
		ixQuery := queries[0]
		all := make([]int, len(m.Books))
		for i := range all {
			all[i] = i
		}
		p := filterPass(mustOpen(t, sets), nil, ixQuery.hashes, -1)
		for _, set := range []struct {
			name  string
			books []int
		}{{"every book", all}, {"books that pass", p.passed}} {
			start := time.Now()
			for _, i := range set.books {
				b, err := os.ReadFile(filepath.Join(dir, m.Books[i].Index))
				if err != nil {
					t.Fatal(err)
				}
				ix, err := OpenIndex(b)
				if err != nil {
					t.Fatal(err)
				}
				for _, w := range ixQuery.words {
					ix.Blocks("he", w)
				}
			}
			t.Logf("%s: index lookups in %s (%d books): %.0f ms", ixQuery.name, set.name, len(set.books), float64(time.Since(start).Microseconds())/1e3)
		}
	}
}

func mustOpen(t *testing.T, sets []FilterSet) *Filters {
	var buf bytes.Buffer
	if err := WriteFilters(&buf, sets, 0); err != nil {
		t.Fatal(err)
	}
	fs, err := OpenFilters(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

type filterQuery struct {
	name, show string
	words      []string
	hashes     []uint64
	truth      []int // the books holding every word
}

// libraryQueries are the measured queries: a made-up word, words held by few
// and by many books (picked from the library), and a phrase of common words.
func libraryQueries(sets []FilterSet) []filterQuery {
	holds := func(i int, h uint64) bool {
		_, ok := slices.BinarySearch(sets[i].Words, h)
		return ok
	}
	mk := func(name string, words ...string) filterQuery {
		q := filterQuery{name: name, words: words, show: strings.Join(words, " ")}
		for _, w := range words {
			q.hashes = append(q.hashes, Hash(w))
		}
		for i := range sets {
			ok := true
			for _, h := range q.hashes {
				ok = ok && holds(i, h)
			}
			if ok {
				q.truth = append(q.truth, i)
			}
		}
		return q
	}
	norm := func(s string) []string { return search.Tokens(s) }

	qs := []filterQuery{mk("no hits", norm("קסזפטרש")...)}
	// Words by the number of books holding them, sampled from random books.
	r := rand.New(rand.NewPCG(5, 6))
	byDF := map[int]filterQuery{}
	want := []int{1, 3, 10, 50, 300}
	for tries := 0; tries < 3000 && len(byDF) < len(want); tries++ {
		b := r.IntN(len(sets))
		if len(sets[b].Words) == 0 {
			continue
		}
		h := sets[b].Words[r.IntN(len(sets[b].Words))]
		df := 0
		for i := range sets {
			if holds(i, h) {
				df++
			}
		}
		k := sort.SearchInts(want, df)
		if k < len(want) && want[k] == df || k < len(want) && df > want[k]*9/10 && df < want[k]*11/10 {
			if _, ok := byDF[want[k]]; !ok {
				q := filterQuery{name: fmt.Sprintf("word in ~%d books", want[k]), show: fmt.Sprintf("hash %016x", h), hashes: []uint64{h}}
				for i := range sets {
					if holds(i, h) {
						q.truth = append(q.truth, i)
					}
				}
				byDF[want[k]] = q
			}
		}
	}
	for _, df := range want {
		if q, ok := byDF[df]; ok {
			qs = append(qs, q)
		}
	}
	qs = append(qs, mk("common word", norm("אמר")...), mk("phrase", norm("אם אין אני לי מי לי")...))
	return qs
}

type passResult struct {
	checks, pages int
	passed        []int
}

// filterPass is a search's filter pass over the library in order: the books
// whose filters hold every word, stopping after limit of them (-1: all). With
// file (fs's bytes), it also counts the 4 KB pages of the file the pass reads.
func filterPass(fs *Filters, file []byte, hashes []uint64, limit int) passResult {
	var r passResult
	pages := map[int]bool{}
	books := len(fs.Books)
	holds := func(entry int, f *fuse.Filter) bool {
		var off int
		if file != nil {
			e := filtersHeader + filterEntrySize*entry
			pages[e/4096] = true
			off = int(binary.LittleEndian.Uint32(file[e+40:]))
		}
		for _, h := range hashes {
			r.checks++
			if file != nil && len(f.Fingerprints) > 0 {
				a, b, c := f.Slots(h)
				for _, s := range [3]uint32{a, b, c} {
					pages[(off+int(s))/4096] = true
				}
			}
			if !f.Contains(h) {
				return false
			}
		}
		return true
	}
	for i := 0; i < books; {
		if fs.Group > 0 && i%fs.Group == 0 {
			g := i / fs.Group
			if !holds(books+g, &fs.Groups[g]) {
				i += fs.Group
				continue
			}
		}
		if holds(i, &fs.Books[i]) {
			r.passed = append(r.passed, i)
			if limit >= 0 && len(r.passed) >= limit {
				break
			}
		}
		i++
	}
	r.pages = len(pages)
	return r
}

// timed is the mean time of f over enough runs to take about 50 ms.
func timed(f func()) time.Duration {
	n := 0
	start := time.Now()
	for time.Since(start) < 50*time.Millisecond {
		f()
		n++
	}
	return time.Since(start) / time.Duration(n)
}
