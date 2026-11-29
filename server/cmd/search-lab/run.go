package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"sefaria/internal/bookfile"
	"sefaria/internal/fuse"
	"sefaria/internal/search"
)

// A Strategy is one way to search offline: how text and queries are
// normalised, which tokens a query word also matches, and what index (if
// any) picks the blocks to verify. Every strategy verifies every candidate
// with search.Match, so the index only changes cost, never the hits, and
// the normaliser and expansion decide the hits.
type Strategy struct {
	Name     string `json:"name"`
	Group    string `json:"group"`
	Desc     string `json:"desc"`
	Norm     Norm   `json:"-"`
	Mode     string `json:"mode"`  // Expander.Mode
	Index    string `json:"index"` // none, block, seg, tri, fts
	Filter   bool   `json:"filter"`
	Spelling bool   `json:"spelling"` // spelling variants at query time, from a vocabulary
}

func strategies() []Strategy {
	v1 := Norm{Name: "v1"}
	marks := Norm{Name: "marks+divine", Marks: true, Divine: true}
	return []Strategy{
		{Name: "raw-index", Group: "normalise", Desc: "No normalisation: niqqud, cantillation, final letters and quote marks kept, in the index and in the query", Norm: Norm{Name: "raw", Raw: true}, Mode: "off", Index: "block"},
		{Name: "scan", Group: "normalise", Desc: "No index: inflate every block and normalise it at search time (production matcher and forms)", Norm: v1, Mode: "prefix", Index: "none"},
		{Name: "baseline", Group: "baseline", Desc: "Production today: normalise v1, block index (.sfi), word filter (.sfw), the lexicon's prefix forms", Norm: v1, Mode: "prefix", Index: "block", Filter: true},
		{Name: "no-filter", Group: "index", Desc: "Production without the optional word filter file", Norm: v1, Mode: "prefix", Index: "block"},
		{Name: "segment-index", Group: "index", Desc: "Index postings per segment instead of per 64 KB block: verify only segments holding the words", Norm: v1, Mode: "prefix", Index: "seg", Filter: true},
		{Name: "trigram-index", Group: "index", Desc: "Index the trigrams of every word per block: also serves word* and substrings offline", Norm: v1, Mode: "prefix", Index: "tri", Filter: false},
		{Name: "pair-index", Group: "index", Desc: "Block index of words plus adjacent word pairs: a phrase looks up its pairs, so blocks that hold the words apart are never inflated", Norm: v1, Mode: "prefix", Index: "pair", Filter: true},
		{Name: "fts5", Group: "index", Desc: "SQLite FTS5 on the phone (contentless, as the server's search.sqlite), text still read from the book files", Norm: v1, Mode: "prefix", Index: "fts"},
		{Name: "exact", Group: "expansion", Desc: "No forms: only the word as typed (expand=0)", Norm: v1, Mode: "off", Index: "block", Filter: true},
		{Name: "all-forms", Group: "expansion", Desc: "All forms of the word's headwords from the lexicon (forms=all)", Norm: v1, Mode: "all", Index: "block", Filter: true},
		{Name: "naive-prefix", Group: "expansion", Desc: "Any legal prefix chain (ו, ש, ד, ב, כ, ל, מ, ה …) + the word, no lexicon", Norm: v1, Mode: "naive", Index: "block", Filter: true},
		{Name: "hybrid-prefix", Group: "expansion", Desc: "The lexicon's prefix forms for words it knows; any legal prefix chain for words it doesn't (17% of tokens: Aramaic, names, later words)", Norm: v1, Mode: "hybrid", Index: "block", Filter: true},
		{Name: "ktiv-mild", Group: "normalise", Desc: "Normalise v1 + fold doubled letters (וו→ו, יי→י) in index and query", Norm: Norm{Name: "ktiv-mild", Ktiv: "mild"}, Mode: "prefix", Index: "block", Filter: true},
		{Name: "ktiv-full", Group: "normalise", Desc: "Normalise v1 + drop every ו and י after a word's first letter (full = defective spelling) in index and query", Norm: Norm{Name: "ktiv-full", Ktiv: "full"}, Mode: "prefix", Index: "block", Filter: true},
		{Name: "spelling-query", Group: "expansion", Desc: "Index unchanged (v1); at query time add the library's words whose ו/י-less skeleton equals the query word's (needs a vocabulary file)", Norm: v1, Mode: "prefix", Index: "block", Filter: true, Spelling: true},
		{Name: "marks-divine", Group: "normalise", Desc: "Keep gershayim/geresh as part of the token (ר\"ע ≠ רע), fold the divine name (ה', יי, יקוק → יהוה); an unmarked query word also matches its marked forms", Norm: marks, Mode: "prefix", Index: "block", Filter: true},
		{Name: "aramaic-alef", Group: "normalise", Desc: "Normalise v1 + fold a word-final א to ה (Aramaic emphatic state)", Norm: Norm{Name: "aramaic-alef", AramaicAlef: true}, Mode: "prefix", Index: "block", Filter: true},
		{Name: "combined", Group: "candidate", Desc: "marks-divine + hybrid-prefix + spelling-query on the production block index and word filter", Norm: marks, Mode: "hybrid", Index: "block", Filter: true, Spelling: true},
	}
}

// fullStrategies run on a whole library with its real index (.sfi) and
// word filter (.sfw) files: the strategies that keep production's tokens.
func fullStrategies() []Strategy {
	var out []Strategy
	for _, s := range strategies() {
		switch s.Name {
		case "baseline", "no-filter", "exact", "all-forms", "naive-prefix", "hybrid-prefix", "spelling-query":
			s.Index = "sfi"
			out = append(out, s)
		}
	}
	return out
}

// Query is a line of the test set.
type Query struct {
	Line    int      `json:"line"`
	Tag     string   `json:"tag"`
	Q       string   `json:"q"`
	Params  string   `json:"params"`
	Must    []string `json:"must"`
	MustNot []string `json:"must_not"`
	None    bool     `json:"none"`
	Note    string   `json:"note"`
	books   []string
	cats    []string
}

func readQueries(path string) []Query {
	f, err := os.Open(path)
	check(err)
	defer f.Close()
	var qs []Query
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		l := sc.Text()
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") {
			continue
		}
		c := strings.Split(l, "\t")
		if len(c) != 6 {
			log.Fatalf("%s:%d: %d columns", path, n, len(c))
		}
		q := Query{Line: n, Tag: c[0], Q: c[1], Params: c[2], Note: c[5]}
		if c[3] == "none" {
			q.None = true
		} else if c[3] != "-" {
			q.Must = strings.Fields(c[3])
		}
		if c[4] != "-" {
			q.MustNot = strings.Fields(c[4])
		}
		if c[2] != "-" {
			v, err := url.ParseQuery(c[2])
			check(err)
			for _, b := range v["book"] {
				q.books = append(q.books, strings.ReplaceAll(b, "_", " "))
			}
			q.cats = v["category"]
		}
		qs = append(qs, q)
	}
	return qs
}

// Engine is a strategy made ready: its indexes built over the library.
type Engine struct {
	S      Strategy
	lib    *Library
	exp    *Expander
	blocks map[*Text]Postings // block, seg (slots) or tri postings
	filt   map[*Book]map[uint64]struct{}
	db     *sql.DB
	rowids map[*Book]int // the book's position, for FTS5 rowids
	sfi    map[*Book]*bookfile.Index
	sfw    map[*Book]*fuse.Filter
	Stats  EngineStats
}

type EngineStats struct {
	IndexBytes    int64   `json:"index_bytes"`    // index files for the library
	FilterBytes   int64   `json:"filter_bytes"`   // word filter file
	FormsBytes    int64   `json:"forms_bytes"`    // the forms table (.sff), if used
	VocabBytes    int64   `json:"vocab_bytes"`    // the vocabulary file (zlib), if used
	BookBytes     int64   `json:"book_bytes"`     // the book files (same for all)
	TextBytes     int64   `json:"text_bytes"`     // inflated default text
	ResidentBytes int64   `json:"resident_bytes"` // heap held for queries: forms, vocabulary
	BuildSeconds  float64 `json:"build_seconds"`
	Keys          int64   `json:"keys"` // distinct index keys, summed over texts
}

func heapNow() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func NewEngine(s Strategy, lib *Library, tmp string) *Engine {
	start := time.Now()
	e := &Engine{S: s, lib: lib, blocks: map[*Text]Postings{}, filt: map[*Book]map[uint64]struct{}{}}
	norm := &e.S.Norm
	h0 := heapNow()
	e.exp = &Expander{Mode: s.Mode, Fold: norm.fold}
	if s.Mode != "off" && s.Mode != "naive" {
		e.exp.Forms = loadForms(lib.Forms, norm)
		if fi, err := os.Stat(filepath.Join(lib.Dir, "..", "library")); err == nil && fi.IsDir() {
			e.Stats.FormsBytes = formsFileBytes(lib)
		}
	}
	if norm.Marks {
		e.exp.Marks = true
	}
	if s.Index == "sfi" {
		e.loadReal()
	}
	// One pass over the library: index keys, filters, vocabulary.
	vocab := map[string]bool{}
	for _, b := range lib.Books {
		if s.Index == "sfi" && !s.Spelling || s.Index == "none" || s.Index == "fts" && !s.Filter && !s.Spelling {
			e.Stats.BookBytes += b.Bytes
			continue
		}
		e.Stats.BookBytes += b.Bytes
		words := map[uint64]struct{}{}
		for _, t := range sortedTexts(b) {
			p := Postings{}
			for bi := range t.Blocks {
				for j, seg := range t.Lines(bi) {
					e.Stats.TextBytes += int64(len(seg) + 1)
					unit := int32(bi)
					if s.Index == "seg" {
						unit = int32(t.First(bi) + j)
					}
					prev := ""
					for _, tok := range norm.Tokens(seg) {
						if s.Index == "pair" && prev != "" {
							p.add(pairHash(prev, tok), unit)
						}
						prev = tok
						h := bookfile.Hash(tok)
						words[h] = struct{}{}
						if s.Spelling {
							vocab[tok] = true
						}
						switch s.Index {
						case "block", "seg", "pair":
							p.add(h, unit)
						case "tri":
							for _, g := range trigrams(tok, false) {
								p.add(g, unit)
							}
						}
					}
				}
			}
			if s.Index == "block" || s.Index == "seg" || s.Index == "tri" || s.Index == "pair" {
				units := len(t.Blocks)
				if s.Index == "seg" {
					units = t.Slots
				}
				e.blocks[t] = p
				e.Stats.Keys += int64(len(p))
				e.Stats.IndexBytes += EncodedSize(p, units) + 160 // + its header entry
			}
		}
		if s.Filter && s.Index != "sfi" {
			e.filt[b] = words
			e.Stats.FilterBytes += FilterBytes(len(words))
		}
	}
	if s.Filter && s.Index != "sfi" {
		e.Stats.FilterBytes += 24
	}
	if s.Spelling {
		key := (&Norm{Ktiv: "full"}).fold
		e.exp.Key = key
		e.exp.Vocab = map[string][]string{}
		var all []string
		for w := range vocab {
			if search.IsHebrew(w) {
				k := key(w)
				e.exp.Vocab[k] = append(e.exp.Vocab[k], w)
				all = append(all, w)
			}
		}
		slices.Sort(all)
		e.Stats.VocabBytes = zlibSize([]byte(strings.Join(all, "\n")))
	}
	if s.Index == "fts" {
		e.buildFTS(tmp)
	}
	e.Stats.ResidentBytes = heapNow() - h0
	// The index maps are the lab's in-memory stand-in for mmapped files: the
	// phone holds none of them on the heap. Count only forms and vocabulary.
	e.Stats.ResidentBytes = residentOf(e)
	e.Stats.BuildSeconds = time.Since(start).Seconds()
	return e
}

// loadReal reads the library's own index and filter files.
func (e *Engine) loadReal() {
	e.sfi, e.sfw = map[*Book]*bookfile.Index{}, map[*Book]*fuse.Filter{}
	for _, b := range e.lib.Books {
		if b.Entry.Index == "" {
			continue
		}
		p, err := os.ReadFile(filepath.Join(e.lib.Dir, b.Entry.Index))
		check(err)
		ix, err := bookfile.OpenIndex(p)
		check(err)
		e.sfi[b] = ix
		e.Stats.IndexBytes += b.Entry.IndexBytes
	}
	if !e.S.Filter || e.lib.Manifest.Filters == nil {
		return
	}
	p, err := os.ReadFile(filepath.Join(e.lib.Dir, e.lib.Manifest.Filters.File))
	check(err)
	fs, err := bookfile.OpenFilters(p)
	check(err)
	e.Stats.FilterBytes = e.lib.Manifest.Filters.Bytes
	byFile := map[string]*fuse.Filter{}
	for i := range fs.Books {
		byFile[fs.SFB[i]] = &fs.Books[i]
	}
	for _, b := range e.lib.Books {
		if f := byFile[b.Entry.File]; f != nil {
			e.sfw[b] = f
		}
	}
}

func residentOf(e *Engine) int64 {
	h0 := heapNow()
	var keep []any
	if e.exp.Forms != nil {
		f := loadForms(e.lib.Forms, &e.S.Norm)
		keep = append(keep, f)
	}
	if e.exp.Vocab != nil {
		m := map[string][]string{}
		for k, v := range e.exp.Vocab {
			m[k] = slices.Clone(v)
		}
		keep = append(keep, m)
	}
	n := heapNow() - h0
	runtime.KeepAlive(keep)
	return max(n, 0)
}

func formsFileBytes(lib *Library) int64 {
	var m bookfile.Manifest
	b, err := os.ReadFile(filepath.Join(lib.Dir, "manifest.json"))
	check(err)
	check(json.Unmarshal(b, &m))
	if m.Forms == nil {
		return 0
	}
	return m.Forms.Bytes
}

func zlibSize(b []byte) int64 {
	var buf bytes.Buffer
	w, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
	w.Write(b)
	w.Close()
	return int64(buf.Len())
}

func sortedTexts(b *Book) []*Text {
	var ts []*Text
	for _, l := range []string{"he", "en"} {
		if t := b.Texts[l]; t != nil {
			ts = append(ts, t)
		}
	}
	return ts
}

func (e *Engine) buildFTS(tmp string) {
	path := filepath.Join(tmp, "fts5-"+e.S.Name+".sqlite")
	os.Remove(path)
	db, err := sql.Open("sqlite", "file:"+path)
	check(err)
	db.SetMaxOpenConns(1)
	for _, l := range []string{"he", "en"} {
		_, err := db.Exec(fmt.Sprintf("CREATE VIRTUAL TABLE %s USING fts5(x, content='', columnsize=0, tokenize='unicode61 remove_diacritics 2')", l))
		check(err)
	}
	tx, err := db.Begin()
	check(err)
	e.rowids = map[*Book]int{}
	for bi, b := range e.lib.Books {
		e.rowids[b] = bi
		for _, t := range sortedTexts(b) {
			st, err := tx.Prepare("INSERT INTO " + t.Lang + "(rowid, x) VALUES (?, ?)")
			check(err)
			for blk := range t.Blocks {
				for j, seg := range t.Lines(blk) {
					if seg == "" {
						continue
					}
					_, err := st.Exec(int64(bi)<<24|int64(t.First(blk)+j), strings.Join(e.S.Norm.Tokens(seg), " "))
					check(err)
				}
			}
			st.Close()
		}
	}
	check(tx.Commit())
	for _, l := range []string{"he", "en"} {
		_, err := db.Exec(fmt.Sprintf("INSERT INTO %s(%s) VALUES('optimize')", l, l))
		check(err)
	}
	_, err = db.Exec("VACUUM")
	check(err)
	fi, err := os.Stat(path)
	check(err)
	e.Stats.IndexBytes = fi.Size()
	e.db = db
}

// Hit is a verified match.
type Hit struct {
	Ref  string
	Kind search.Kind
}

// Cost counts the work of one search, independent of the machine.
type Cost struct {
	BooksOpened   int `json:"books_opened"`   // books whose index was consulted
	Lookups       int `json:"lookups"`        // index keys looked up
	Blocks        int `json:"blocks"`         // blocks inflated
	InflatedBytes int `json:"inflated_bytes"` // their text
	Verified      int `json:"verified"`       // segments run through the matcher
}

// Search runs q in offline order (tier 1: every clause exact, then tier 2;
// each in library order) up to limit hits (0: all).
func (e *Engine) Search(q Query, limit int) (hits []Hit, c Cost, unsupported bool) {
	terms := e.S.Norm.Parse(q.Q)
	if len(terms) == 0 {
		return nil, c, false
	}
	cl := e.exp.Expand(terms)
	prefix := false
	for _, t := range terms {
		prefix = prefix || t.Prefix
	}
	if prefix && (e.S.Index == "block" || e.S.Index == "seg" || e.S.Index == "sfi" || e.S.Index == "pair") {
		return nil, c, true // hashed whole words can't serve word*
	}
	lang := "en"
	if search.IsHebrew(q.Q) {
		lang = "he"
	}
	books := e.scope(q)
	for tier := 1; tier <= 2; tier++ {
		exact := tier == 1
		if e.S.Index == "fts" {
			hits = e.ftsTier(books, lang, cl, exact, limit, hits, &c)
		} else {
			for _, b := range books {
				t := b.Texts[lang]
				if t == nil {
					continue
				}
				if e.S.Filter && !e.mayHold(b, cl, exact) {
					continue
				}
				hits = e.searchText(t, cl, exact, limit, hits, &c)
				if limit > 0 && len(hits) >= limit {
					break
				}
			}
		}
		if limit > 0 && len(hits) >= limit {
			return hits[:limit], c, false
		}
	}
	return hits, c, false
}

func (e *Engine) scope(q Query) []*Book {
	if len(q.books) == 0 && len(q.cats) == 0 {
		return e.lib.Books
	}
	var out []*Book
	for _, b := range e.lib.Books {
		ok := slices.Contains(q.books, b.Title)
		for _, c := range q.cats {
			ok = ok || strings.HasPrefix(strings.Join(b.Cat.Categories, "/")+"/", c+"/")
		}
		if ok {
			out = append(out, b)
		}
	}
	return out
}

// alternatives are the tokens a word may appear as: for tier 1 the word
// and forms of kind Exact (marked spellings of an unmarked query word).
func alternatives(w search.Word, exact bool) []string {
	out := []string{w.Text}
	for f, k := range w.Forms {
		if !exact || k == search.Exact {
			out = append(out, f)
		}
	}
	return out
}

func (e *Engine) mayHold(b *Book, cl []search.Clause, exact bool) bool {
	if e.S.Index == "sfi" {
		f := e.sfw[b]
		if f == nil {
			return true
		}
		for _, c := range cl {
			for _, w := range c {
				ok := false
				for _, a := range alternatives(w, exact) {
					if f.Contains(bookfile.Hash(a)) {
						ok = true
						break
					}
				}
				if !ok {
					return false
				}
			}
		}
		return true
	}
	f := e.filt[b]
	for _, c := range cl {
		for _, w := range c {
			if w.Prefix {
				continue // a filter of whole words can't rule out a prefix
			}
			ok := false
			for _, a := range alternatives(w, exact) {
				if _, in := f[bookfile.Hash(a)]; in {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

// candidates returns the units (blocks, or slots for seg) that may hold a
// match, ascending, or nil for "all blocks" (no index).
func (e *Engine) candidates(t *Text, cl []search.Clause, exact bool, c *Cost) []int32 {
	if e.S.Index == "sfi" {
		ix := e.sfi[t.Book]
		if ix == nil {
			return nil
		}
		c.BooksOpened++
		var acc []int32
		for ci, cla := range cl {
			for wi, w := range cla {
				var u []int32
				for _, a := range alternatives(w, exact) {
					c.Lookups++
					var l []int32
					for _, x := range ix.Blocks(t.Lang, a) {
						l = append(l, int32(x))
					}
					u = union(u, l)
				}
				if ci == 0 && wi == 0 {
					acc = u
				} else {
					acc = intersect(acc, u)
				}
				if len(acc) == 0 {
					return []int32{}
				}
			}
		}
		return acc
	}
	p := e.blocks[t]
	if p == nil {
		return nil
	}
	c.BooksOpened++
	var acc []int32
	first := true
	for _, cla := range cl {
		if e.S.Index == "pair" && len(cla) >= 2 {
			for i := 0; i+1 < len(cla); i++ {
				var u []int32
				for _, a := range alternatives(cla[i], exact) {
					for _, b := range alternatives(cla[i+1], exact) {
						c.Lookups++
						u = union(u, p[pairHash(a, b)])
					}
				}
				if first {
					acc, first = u, false
				} else {
					acc = intersect(acc, u)
				}
				if len(acc) == 0 {
					return []int32{}
				}
			}
			continue
		}
		for _, w := range cla {
			var u []int32
			for _, a := range alternatives(w, exact) {
				if e.S.Index == "tri" {
					u = union(u, e.triLookup(p, a, w.Prefix && a == w.Text, c))
				} else {
					c.Lookups++
					u = union(u, p[bookfile.Hash(a)])
				}
			}
			if first {
				acc, first = u, false
			} else {
				acc = intersect(acc, u)
			}
			if len(acc) == 0 {
				return []int32{}
			}
		}
	}
	return acc
}

// pairHash is the key of two adjacent tokens.
func pairHash(a, b string) uint64 { return bookfile.Hash(a + "\x00" + b) }

func (e *Engine) triLookup(p Postings, w string, prefix bool, c *Cost) []int32 {
	var acc []int32
	for i, g := range trigrams(w, prefix) {
		c.Lookups++
		if i == 0 {
			acc = p[g]
		} else {
			acc = intersect(acc, p[g])
		}
		if len(acc) == 0 {
			return nil
		}
	}
	return acc
}

func union(a, b []int32) []int32 {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]int32, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || i < len(a) && a[i] < b[j]:
			out = append(out, a[i])
			i++
		case i == len(a) || b[j] < a[i]:
			out = append(out, b[j])
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	return out
}

func intersect(a, b []int32) []int32 {
	var out []int32
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] < b[j]:
			i++
		case b[j] < a[i]:
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	return out
}

func (e *Engine) searchText(t *Text, cl []search.Clause, exact bool, limit int, hits []Hit, c *Cost) []Hit {
	cand := e.candidates(t, cl, exact, c)
	verify := func(bi int, lines []string, only map[int]bool) bool {
		for j, seg := range lines {
			if seg == "" || only != nil && !only[t.First(bi)+j] {
				continue
			}
			c.Verified++
			h, ok := search.Match(e.S.Norm.Tokens(seg), cl)
			if !ok || (h.Kind == search.Exact) != exact {
				continue
			}
			hits = append(hits, Hit{t.RefURL(t.First(bi) + j), h.Kind})
			if limit > 0 && len(hits) >= limit {
				return true
			}
		}
		return false
	}
	inflate := func(bi int) []string {
		lines := t.Lines(bi)
		c.Blocks++
		for _, l := range lines {
			c.InflatedBytes += len(l) + 1
		}
		return lines
	}
	switch {
	case cand == nil: // no index: every block
		for bi := range t.Blocks {
			if verify(bi, inflate(bi), nil) {
				break
			}
		}
	case e.S.Index == "seg":
		byBlock := map[int]map[int]bool{}
		var order []int
		for _, s := range cand {
			bi := sort.Search(len(t.Blocks), func(k int) bool { return t.First(k) > int(s) }) - 1
			if byBlock[bi] == nil {
				byBlock[bi] = map[int]bool{}
				order = append(order, bi)
			}
			byBlock[bi][int(s)] = true
		}
		for _, bi := range order {
			if verify(bi, inflate(bi), byBlock[bi]) {
				break
			}
		}
	default:
		for _, bi := range cand {
			if verify(int(bi), inflate(int(bi)), nil) {
				break
			}
		}
	}
	return hits
}

func (e *Engine) ftsTier(books []*Book, lang string, cl []search.Clause, exact bool, limit int, hits []Hit, c *Cost) []Hit {
	q := cl
	if exact {
		q = make([]search.Clause, len(cl))
		for i, cla := range cl {
			q[i] = slices.Clone(cla)
			q[i][0].Forms = nil
		}
	}
	expr := search.Expr(q)
	byPos := map[int]*Book{}
	for _, b := range books {
		byPos[e.rowids[b]] = b
	}
	all := len(books) == len(e.lib.Books)
	rows, err := e.db.Query(fmt.Sprintf("SELECT rowid FROM %s WHERE %s MATCH ? ORDER BY rowid", lang, lang), expr)
	if err != nil {
		return hits // e.g. a token FTS5 can't parse
	}
	defer rows.Close()
	var lastT *Text
	lastB := -1
	var lines []string
	c.BooksOpened = len(books)
	for rows.Next() {
		var id int64
		check(rows.Scan(&id))
		b := byPos[int(id>>24)]
		if b == nil && !all {
			continue
		}
		if b == nil {
			b = e.lib.Books[id>>24]
		}
		t := b.Texts[lang]
		slot := int(id & (1<<24 - 1))
		bi := sort.Search(len(t.Blocks), func(k int) bool { return t.First(k) > slot }) - 1
		if t != lastT || bi != lastB {
			lines = t.Lines(bi)
			c.Blocks++
			for _, l := range lines {
				c.InflatedBytes += len(l) + 1
			}
			lastT, lastB = t, bi
		}
		c.Verified++
		h, ok := search.Match(e.S.Norm.Tokens(lines[slot-t.First(bi)]), cl)
		if !ok || (h.Kind == search.Exact) != exact {
			continue
		}
		hits = append(hits, Hit{t.RefURL(slot), h.Kind})
		if limit > 0 && len(hits) >= limit {
			break
		}
	}
	return hits
}

// ---- the run

type QueryResult struct {
	Line        int      `json:"line"`
	Hits        int      `json:"hits"`
	Pass        bool     `json:"pass"`
	Unsupported bool     `json:"unsupported,omitempty"`
	Missed      []string `json:"missed,omitempty"`
	FalseHits   []string `json:"false_hits,omitempty"`
	FirstPage   bool     `json:"first_page"` // every must ref among the first 20
	FullMs      float64  `json:"full_ms"`
	PageMs      float64  `json:"page_ms"`
	AllocKB     float64  `json:"alloc_kb"`
	Cost        Cost     `json:"cost"`
	PageCost    Cost     `json:"page_cost"`
}

type StrategyResult struct {
	Strategy
	NormName string        `json:"norm"`
	Stats    EngineStats   `json:"stats"`
	Results  []QueryResult `json:"results"`
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	build := fs.String("build", "/home/user/data/corpus/CURRENT", "build directory")
	qpath := fs.String("queries", "internal/search/testdata/offline_queries.tsv", "test set")
	out := fs.String("out", "lab-results.json", "results file")
	only := fs.String("only", "", "comma-separated strategy names")
	reps := fs.Int("reps", 3, "timed repetitions (median)")
	tmp := fs.String("tmp", os.TempDir(), "directory for FTS5 files")
	set := fs.String("set", "lab", "lab: every strategy, indexes built here; full: production-token strategies on the build's real index files")
	fs.Parse(args)
	lib, err := OpenLibrary(*build)
	check(err)
	qs := readQueries(*qpath)
	checkRefs(lib, qs)
	var res []StrategyResult
	list := strategies()
	if *set == "full" {
		list = fullStrategies()
	}
	for _, s := range list {
		if *only != "" && !slices.Contains(strings.Split(*only, ","), s.Name) {
			continue
		}
		e := NewEngine(s, lib, *tmp)
		sr := StrategyResult{Strategy: s, NormName: s.Norm.Name, Stats: e.Stats}
		pass := 0
		for _, q := range qs {
			r := evaluate(e, q, *reps)
			if r.Pass {
				pass++
			}
			sr.Results = append(sr.Results, r)
		}
		log.Printf("%-16s pass %d/%d  index %.2f MB  filter %.2f MB  build %.1fs", s.Name, pass, len(qs), float64(e.Stats.IndexBytes)/1e6, float64(e.Stats.FilterBytes)/1e6, e.Stats.BuildSeconds)
		res = append(res, sr)
		{
			b, err := json.MarshalIndent(map[string]any{"queries": qs, "strategies": res, "library": libInfo(lib)}, "", " ")
			check(err)
			check(os.WriteFile(*out, b, 0o644))
		}
		if e.db != nil {
			e.db.Close()
		}
		e = nil
		runtime.GC()
	}
	b, err := json.MarshalIndent(map[string]any{"queries": qs, "strategies": res, "library": libInfo(lib)}, "", " ")
	check(err)
	check(os.WriteFile(*out, b, 0o644))
}

func libInfo(lib *Library) map[string]any {
	var books []string
	for _, b := range lib.Books {
		books = append(books, b.Title)
	}
	return map[string]any{"books": books, "dir": lib.Dir, "go": runtime.Version(), "cpus": runtime.NumCPU()}
}

func evaluate(e *Engine, q Query, reps int) QueryResult {
	r := QueryResult{Line: q.Line}
	var full []Hit
	var fullT, pageT []float64
	for i := 0; i < reps; i++ {
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		t0 := time.Now()
		h, c, uns := e.Search(q, 0)
		fullT = append(fullT, float64(time.Since(t0).Microseconds())/1000)
		runtime.ReadMemStats(&m1)
		r.AllocKB = float64(m1.TotalAlloc-m0.TotalAlloc) / 1024
		full, r.Cost, r.Unsupported = h, c, uns
		t0 = time.Now()
		_, pc, _ := e.Search(q, 20)
		pageT = append(pageT, float64(time.Since(t0).Microseconds())/1000)
		r.PageCost = pc
	}
	r.FullMs, r.PageMs = median(fullT), median(pageT)
	r.Hits = len(full)
	covered := func(want string, hs []Hit) bool {
		for _, h := range hs {
			if Covers(want, h.Ref) {
				return true
			}
		}
		return false
	}
	first := full
	if len(first) > 20 {
		first = first[:20]
	}
	r.FirstPage = true
	for _, m := range q.Must {
		if !covered(m, full) {
			r.Missed = append(r.Missed, m)
		}
		if !covered(m, first) {
			r.FirstPage = false
		}
	}
	for _, m := range q.MustNot {
		if covered(m, full) {
			r.FalseHits = append(r.FalseHits, m)
		}
	}
	r.Pass = !r.Unsupported && len(r.Missed) == 0 && len(r.FalseHits) == 0 && (!q.None || r.Hits == 0)
	return r
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}

// checkRefs warns about test refs that name no slot in the build: a typo,
// or a book outside it.
func checkRefs(lib *Library, qs []Query) {
	have := map[string]bool{}
	for _, b := range lib.Books {
		for _, t := range b.Texts {
			if t.Lang != "he" && t.Lang != "en" {
				continue
			}
			for bi := range t.Blocks {
				for j := t.First(bi); j < t.End(bi); j++ {
					u := t.RefURL(j)
					for {
						have[u] = true
						i := strings.LastIndexByte(u, '.')
						if i < 0 {
							break
						}
						u = u[:i]
					}
				}
			}
		}
	}
	for _, q := range qs {
		for _, r := range append(slices.Clone(q.Must), q.MustNot...) {
			if !have[r] {
				log.Printf("test line %d: ref %s is not in the build", q.Line, r)
			}
		}
	}
}
