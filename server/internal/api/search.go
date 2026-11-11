package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/hebrew"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

// Search limits (SERVER_SPEC §6.6).
const (
	SearchLimit    = 20
	MaxSearchLimit = 50
	searchTimeout  = 2 * time.Second
	CompleteLimit  = 10
	// sections a completion lists, at most: they are many ("מנחה" is in every siddur)
	CompleteSections = 20
)

// run is a half-open range of positions in the index's search order.
type run struct{ lo, hi int }

// searchIndex is the open index and the catalog's books in its order.
type searchIndex struct {
	*search.Index
	pos        map[*catalog.Book]int
	books      []*catalog.Book // by position
	catIndex   []int           // by position: the book's index in the catalog
	categories map[string][]run
}

// newSearchIndex maps the index's book order onto the catalog; an index from
// another build (a title the catalog lacks) is an error.
func newSearchIndex(ix *search.Index, c *catalog.Catalog) (*searchIndex, error) {
	si := &searchIndex{Index: ix, pos: map[*catalog.Book]int{}, categories: map[string][]run{}}
	catIndex := map[*catalog.Book]int{}
	for i, b := range c.Books {
		catIndex[b] = i
	}
	for p, t := range ix.Books {
		b := c.BookByTitle(t)
		if b == nil || b.Title != t {
			return nil, fmt.Errorf("search.sqlite: book %q is not in the catalog (index from another build?)", t)
		}
		si.pos[b] = p
		si.books = append(si.books, b)
		si.catIndex = append(si.catIndex, catIndex[b])
	}
	// Every category path ("Tanakh/Torah") as runs of positions; the search
	// order puts texts before commentaries, so most categories are one or two runs.
	members := map[string][]int{}
	for p, b := range si.books {
		for d := 1; d <= len(b.Categories); d++ {
			k := strings.Join(b.Categories[:d], "/")
			members[k] = append(members[k], p)
		}
	}
	for k, ps := range members {
		var rs []run
		for _, p := range ps { // ascending, since positions were visited in order
			if n := len(rs); n > 0 && rs[n-1].hi == p {
				rs[n-1].hi++
			} else {
				rs = append(rs, run{p, p + 1})
			}
		}
		si.categories[k] = rs
	}
	return si, nil
}

type searchHit struct {
	Ref     string `json:"ref"`
	Human   string `json:"human"`
	HeRef   string `json:"he_ref"`
	Book    string `json:"book"`
	Snippet string `json:"snippet"`
	Match   string `json:"match"` // exact, prefix or form (SERVER_SPEC §6.6)
}

type searchResult struct {
	Lang  string              `json:"lang"`
	Hits  []searchHit         `json:"hits"`
	Forms map[string][]string `json:"forms,omitempty"` // query word -> the forms it also matched
	Total int                 `json:"total,omitempty"` // ranked results: the candidates scored (at most RankLimit)
	Next  string              `json:"next,omitempty"`  // cursor of the next page
}

// searchBatch is how many candidates are read from the index at a time; the
// matcher drops some, so a page may take several batches.
const searchBatch = 200

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	if s.ix == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "search_unavailable", "this build has no search index")
		return
	}
	q := r.URL.Query()
	terms := search.Parse(q.Get("q"))
	if len(terms) == 0 {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "missing q")
		return
	}
	if search.TooLong(q.Get("q"), terms) || len(q["drop"]) > maxDrop {
		s.fail(w, r, http.StatusBadRequest, "bad_param",
			fmt.Sprintf("query too long: at most %d words and %d letters", search.MaxQueryWords, search.MaxQueryRunes))
		return
	}
	lang := q.Get("lang")
	switch lang {
	case "":
		lang = "en"
		if search.IsHebrew(q.Get("q")) {
			lang = "he"
		}
	case "he", "en":
	default:
		s.fail(w, r, http.StatusBadRequest, "bad_param", "lang must be he or en")
		return
	}
	limit := SearchLimit
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			s.fail(w, r, http.StatusBadRequest, "bad_param", "bad limit")
			return
		}
		limit = min(n, MaxSearchLimit)
	}
	runs, missing := s.ix.scope(s.c.Catalog, q["book"], q["category"])
	if missing != "" {
		s.fail(w, r, http.StatusNotFound, "not_found", missing)
		return
	}
	x := search.Expansion{Off: q.Get("expand") == "0", All: q.Get("forms") == "all", Drop: map[string]bool{}}
	for _, d := range q["drop"] {
		x.Drop[search.Normalize(d)] = true
	}
	clauses := search.Expand(terms, s.forms, x)
	exact := search.Expand(terms, nil, search.Expansion{})
	order := cmp.Or(q.Get("order"), "rank")
	if order != "rank" && order != "library" {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "order must be rank or library")
		return
	}
	res := searchResult{Lang: lang, Hits: []searchHit{}}
	// A page of a ranking that is still cached needs no search.
	key := rankKey(lang, clauses, runs)
	rk := s.ranks.get(key, time.Now())
	if order != "rank" || rk == nil {
		// Searches run a few at a time: each one verifies on every core, so more
		// at once only make all of them slower. The rest wait their turn, briefly.
		if !s.searchTurn(r.Context()) {
			w.Header().Set("Retry-After", "1")
			s.fail(w, r, http.StatusServiceUnavailable, "search_busy", "too many searches at once; try again")
			return
		}
		defer func() { <-s.searching }()
	}
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	var err error
	if order == "rank" {
		if rk == nil {
			if rk, err = s.rank(ctx, lang, clauses, runs); err == nil {
				s.ranks.put(key, rk, time.Now())
			}
		}
		if err == nil {
			err = s.rankedPage(&res, rk, lang, clauses, q.Get("cursor"), limit)
		}
	} else {
		err = s.libraryPage(ctx, &res, lang, clauses, exact, runs, q.Get("cursor"), limit)
	}
	if errors.Is(err, errBadCursor) {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "bad cursor")
		return
	} else if errors.Is(err, context.DeadlineExceeded) {
		s.fail(w, r, http.StatusServiceUnavailable, "search_failed", "the search took too long; try a narrower one")
		return
	} else if err != nil {
		s.fail(w, r, http.StatusServiceUnavailable, "search_failed", err.Error())
		return
	}
	for _, c := range clauses {
		for _, wd := range c {
			if len(wd.Forms) > 0 {
				if res.Forms == nil {
					res.Forms = map[string][]string{}
				}
				res.Forms[wd.Text] = search.SortedForms(wd.Forms)
			}
		}
	}
	s.json(w, r, res)
}

var errBadCursor = errors.New("bad cursor")

// A ranked search scores verified candidates until it has RankLimit of them
// (K in SERVER_SPEC §6.6) or has verified RankTokens tokens, whichever comes
// first: verifying is most of its time, and long segments cost more. They are
// taken bucket by bucket, so when a query has more, the most linked segments
// are the ones ranked. Both limits depend only on the build and the query, so
// every page of a query sees the same ranking.
//
// A third limit is time: after rankBudget it ranks what it has. That depends on
// the load, so such a ranking is kept only briefly (rankCache).
const (
	RankLimit  = 2000
	RankTokens = 100_000
	rankBudget = 1500 * time.Millisecond
	// searchWait is how long a search waits for its turn before search_busy.
	searchWait = time.Second
	// maxDrop is the most drop= forms a search takes.
	maxDrop = 64
)

type candidate struct {
	id  int64
	hit search.Hit
	n   int // tokens
	sc  float64
}

// searchTurn waits for one of the search slots; false if none came free in
// searchWait or the client went away. The caller gives the slot back.
func (s *Server) searchTurn(ctx context.Context) bool {
	select {
	case s.searching <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(searchWait)
	defer t.Stop()
	select {
	case s.searching <- struct{}{}:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// A span is a range of rowids, after < rowid < before.
type span struct{ after, before int64 }

// rankSpans are the rowid ranges a ranked search reads, in order: bucket by
// bucket, each run of the scope. The whole library is one range (the buckets
// follow one another in rowid order), so its search opens one cursor.
func (si *searchIndex) rankSpans(runs []run) []span {
	if len(runs) == 1 && runs[0].lo == 0 && runs[0].hi == len(si.books) {
		return []span{{-1, search.InBucket(search.Buckets, 0)}}
	}
	var out []span
	for b := range search.Buckets {
		for _, rn := range runs {
			out = append(out, span{search.InBucket(b, search.RowID(rn.lo, 0)) - 1, search.InBucket(b, search.RowID(rn.hi, 0))})
		}
	}
	return out
}

// rank verifies and scores the candidates of q in the scope and returns them
// best first.
func (s *Server) rank(ctx context.Context, lang string, q []search.Clause, runs []run) (*ranking, error) {
	start := time.Now()
	expr := search.Expr(q)
	var cands []candidate
	tokens, partial := 0, false
collect:
	for _, sp := range s.ix.rankSpans(runs) {
		cur, err := s.ix.Open(ctx, lang, expr, sp.after, sp.before)
		if err != nil {
			return nil, err
		}
		for {
			ids, err := cur.Next(searchBatch)
			if err != nil {
				cur.Close()
				// out of time with candidates in hand: rank those
				if partial = len(cands) > 0 && errors.Is(err, context.DeadlineExceeded); partial {
					break collect
				}
				return nil, err
			}
			for _, c := range s.verify(lang, ids, q) {
				if c.n > 0 {
					cands = append(cands, c)
					tokens += c.n
					if len(cands) == RankLimit || tokens >= RankTokens {
						cur.Close()
						break collect
					}
				}
			}
			if len(ids) < searchBatch {
				break
			}
			if partial = time.Since(start) > rankBudget; partial {
				cur.Close()
				break collect
			}
		}
		cur.Close()
	}
	// the idf lookup is a few rows by key: it gets its own moment even if the collecting used the request's
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 200*time.Millisecond)
	defer cancel()
	idf, err := s.clauseIDF(ictx, lang, q)
	if err != nil {
		return nil, err
	}
	for i := range cands {
		c := &cands[i]
		p, slot := search.SplitRowID(c.id)
		b := s.ix.books[p]
		links := int(s.slotLinks[s.ix.catIndex[p]][slot])
		c.sc = search.Score(search.Scored{Hit: c.hit, Tokens: c.n, Links: links, Text: !search.IsDependent(b)}, q, idf, s.ix.AvgLen[lang], search.DefaultWeights)
		assert.That(c.sc >= 0 && !math.IsNaN(c.sc), "score %v of row %d", c.sc, c.id)
	}
	slices.SortStableFunc(cands, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.sc, a.sc), cmp.Compare(search.Place(a.id), search.Place(b.id)))
	})
	rk := &ranking{ids: make([]int64, len(cands)), kinds: make([]search.Kind, len(cands)), partial: partial}
	for i, c := range cands {
		rk.ids[i], rk.kinds[i] = c.id, c.hit.Kind
	}
	return rk, nil
}

// rankedPage fills res with the page of ranking rk at the cursor, an offset
// into it ("r<base 36>").
func (s *Server) rankedPage(res *searchResult, rk *ranking, lang string, q []search.Clause, cursor string, limit int) error {
	offset := 0
	if cursor != "" {
		n, err := strconv.ParseInt(strings.TrimPrefix(cursor, "r"), 36, 64)
		if err != nil || !strings.HasPrefix(cursor, "r") || n < 0 {
			return errBadCursor
		}
		offset = int(min(n, int64(len(rk.ids))))
	}
	res.Total = len(rk.ids)
	for i := offset; i < len(rk.ids) && i < offset+limit; i++ {
		res.Hits = append(res.Hits, s.hit(lang, rk.ids[i], rk.kinds[i], q))
	}
	if offset+limit < len(rk.ids) {
		res.Next = "r" + strconv.FormatInt(int64(offset+limit), 36)
	}
	return nil
}

// slotLinks counts the links of every slot of every book (as counts does),
// once at startup: a few MB, and ranking then needs no lookups.
func slotLinks(c *corpus.Corpus) [][]uint16 {
	out := make([][]uint16, len(c.Catalog.Books))
	for i, b := range c.Catalog.Books {
		n := make([]uint16, b.Slots)
		if c.Links != nil {
			for j := range b.LinksN {
				r := c.Links.At(b.LinksOff + j)
				if r.SrcCoarse() {
					continue
				}
				for k := int(r.SrcStart); k < int(r.SrcEnd) && k < b.Slots; k++ {
					if n[k] < 1<<16-1 {
						n[k]++
					}
				}
			}
		}
		out[i] = n
	}
	return out
}

// verify matches each candidate's segment against q, on all cores; a
// candidate that doesn't match comes back with n == 0. Order is kept.
func (s *Server) verify(lang string, ids []int64, q []search.Clause) []candidate {
	out := make([]candidate, len(ids))
	workers := min(runtime.GOMAXPROCS(0), len(ids))
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(ids); i += workers {
				toks := search.Tokens(s.segment(lang, ids[i]))
				if h, ok := search.Match(toks, q); ok {
					out[i] = candidate{id: ids[i], hit: h, n: max(len(toks), 1)}
				}
			}
		}()
	}
	wg.Wait()
	return out
}

// clauseIDF is each clause's idf: the sum over its words, a word's frequency
// counting its forms too.
func (s *Server) clauseIDF(ctx context.Context, lang string, q []search.Clause) ([]float64, error) {
	var terms []string
	for _, c := range q {
		for _, w := range c {
			terms = append(terms, w.Text)
			terms = append(terms, search.SortedForms(w.Forms)...)
		}
	}
	df, err := s.ix.DF(ctx, lang, terms)
	if err != nil {
		return nil, err
	}
	n := s.ix.Rows[lang]
	idf := make([]float64, len(q))
	for i, c := range q {
		for _, w := range c {
			d := df[w.Text]
			for f := range w.Forms {
				d += df[f]
			}
			idf[i] += search.IDF(max(n, d), d)
		}
	}
	return idf, nil
}

// libraryPage returns the page at the cursor in library order: tier 1 holds
// the hits where every clause matched exactly, tier 2 the rest, each in place
// order. The cursor is the last place, prefixed "2." in tier 2.
func (s *Server) libraryPage(ctx context.Context, res *searchResult, lang string, q, exact []search.Clause, runs []run, cursor string, limit int) error {
	tier, after := 1, int64(-1)
	if cursor != "" {
		if t, rest, ok := strings.Cut(cursor, "."); ok {
			if t != "2" {
				return errBadCursor
			}
			tier, cursor = 2, rest
		}
		n, err := strconv.ParseInt(cursor, 36, 64)
		if err != nil {
			return errBadCursor
		}
		after = n
	}
	exprs := map[int]string{1: search.Expr(exact)}
	if e := search.Expr(q); e != exprs[1] {
		exprs[2] = "(" + e + ") NOT (" + exprs[1] + ")"
	}
	for ; tier <= 2 && exprs[tier] != ""; tier, after = tier+1, -1 {
		for _, rn := range runs {
			lo, hi := search.RowID(rn.lo, 0), search.RowID(rn.hi, 0)
			if after >= hi {
				continue
			}
			full := false
			err := s.inPlaceOrder(ctx, lang, exprs[tier], max(after, lo-1), hi, func(id int64) bool {
				h, ok := search.Match(search.Tokens(s.segment(lang, id)), q)
				if !ok || (tier == 1) != (h.Kind == search.Exact) {
					return true
				}
				res.Hits = append(res.Hits, s.hit(lang, id, h.Kind, q))
				if len(res.Hits) == limit {
					res.Next = strconv.FormatInt(search.Place(id), 36)
					if tier == 2 {
						res.Next = "2." + res.Next
					}
					full = true
					return false
				}
				return true
			})
			if err != nil || full {
				return err
			}
		}
	}
	return nil
}

// inPlaceOrder calls fn with the rowids matching expr whose place is in
// (after, before), in place order across the buckets, until fn returns false.
// It merges one cursor per bucket, each opened when first needed.
func (s *Server) inPlaceOrder(ctx context.Context, lang, expr string, after, before int64, fn func(id int64) bool) error {
	type stream struct {
		cur  *search.Cursor
		buf  []int64
		done bool
	}
	var st [search.Buckets]stream
	defer func() {
		for b := range st {
			if st[b].cur != nil {
				st[b].cur.Close()
			}
		}
	}()
	last := after
	for {
		best := -1
		for b := range st {
			x := &st[b]
			if len(x.buf) == 0 && !x.done {
				if x.cur == nil {
					c, err := s.ix.Open(ctx, lang, expr, search.InBucket(b, after), search.InBucket(b, before))
					if err != nil {
						return err
					}
					x.cur = c
				}
				ids, err := x.cur.Next(searchBatch)
				if err != nil {
					return err
				}
				x.buf, x.done = ids, len(ids) < searchBatch
			}
			if len(x.buf) > 0 && (best < 0 || search.Place(x.buf[0]) < search.Place(st[best].buf[0])) {
				best = b
			}
		}
		if best < 0 {
			return nil
		}
		id := st[best].buf[0]
		st[best].buf = st[best].buf[1:]
		assert.That(search.Place(id) > last && search.Place(id) < before, "place %d of row %d outside (%d, %d): a slot is in one bucket only", search.Place(id), id, last, before)
		last = search.Place(id)
		if !fn(id) {
			return nil
		}
	}
}

func (s *Server) segment(lang string, id int64) string {
	p, slot := search.SplitRowID(id)
	assert.That(p < len(s.ix.books) && slot < s.ix.books[p].Slots, "row %d: no slot %d in book %d", id, slot, p)
	return s.c.Segments(s.ix.books[p].DefaultVersion(lang), slot, slot+1)[0]
}

func (s *Server) hit(lang string, id int64, kind search.Kind, q []search.Clause) searchHit {
	p, slot := search.SplitRowID(id)
	b := s.ix.books[p]
	rf := ref.At(b, slot)
	return searchHit{Ref: rf.URL(), Human: rf.Human(), HeRef: rf.Hebrew(), Book: b.Title,
		Snippet: search.Snippet(s.segment(lang, id), q), Match: kind.String()}
}

// scope returns the runs of positions that the books and categories name,
// merged and in order: all books when both are empty. missing names the first
// one that doesn't exist.
func (si *searchIndex) scope(c *catalog.Catalog, books, categories []string) (runs []run, missing string) {
	if len(books) == 0 && len(categories) == 0 {
		return []run{{0, len(si.books)}}, ""
	}
	var all []run
	for _, t := range books {
		b := c.BookByTitle(t)
		p, ok := si.pos[b]
		if b == nil || !ok {
			return nil, "no book " + t
		}
		all = append(all, run{p, p + 1})
	}
	for _, k := range categories {
		rs, ok := si.categories[k]
		if !ok {
			return nil, "no category " + k
		}
		all = append(all, rs...)
	}
	slices.SortFunc(all, func(a, b run) int { return cmp.Compare(a.lo, b.lo) })
	for _, rn := range all {
		if n := len(runs); n > 0 && rn.lo <= runs[n-1].hi {
			runs[n-1].hi = max(runs[n-1].hi, rn.hi)
		} else {
			runs = append(runs, rn)
		}
	}
	if assert.On {
		for i, rn := range runs {
			assert.That(rn.lo < rn.hi && rn.hi <= len(si.books) && (i == 0 || runs[i-1].hi < rn.lo), "scope runs %v: must be sorted, apart and inside the index", runs)
		}
	}
	return runs, ""
}

// ---- /v1/complete ----

type completion struct {
	Kind  string `json:"kind"` // "ref" (the query parses as a ref), "book" or "section" (a named place in a book)
	Ref   string `json:"ref"`
	Title string `json:"title"`
	He    string `json:"he"`
	Book  string `json:"book"`
}

// A titleSuffix is a book's title from the start of one of its words on,
// normalised like refs are. The sorted suffixes of every title answer "which
// titles have this at the start, or at the start of a later word" with a
// binary search instead of a pass over every title.
type titleSuffix struct {
	s    string
	book int32
	rank uint8 // 0: a primary title's start; 1: an alternate's; 2 and 3: the same at a later word
}

func titleSuffixes(c *catalog.Catalog) []titleSuffix {
	var ts []titleSuffix
	add := func(title string, book int, alt uint8) {
		n := hebrew.NormalizeTitle(title)
		if n == "" {
			return
		}
		ts = append(ts, titleSuffix{n, int32(book), alt})
		for i := 1; i < len(n); i++ {
			if n[i-1] == ' ' {
				ts = append(ts, titleSuffix{n[i:], int32(book), 2 + alt})
			}
		}
	}
	for i, b := range c.Books {
		add(b.Title, i, 0)
		add(b.He, i, 0)
		for _, t := range b.AltTitles {
			add(t, i, 1)
		}
	}
	slices.SortFunc(ts, func(x, y titleSuffix) int {
		return cmp.Or(strings.Compare(x.s, y.s), cmp.Compare(x.book, y.book), cmp.Compare(x.rank, y.rank))
	})
	return ts
}

// complete suggests a ref (when q parses as one) and then books whose title
// starts with q, then books with a word of a title starting with q
// ("Orach" → Shulchan Arukh, Orach Chayim). Primary titles rank above
// alternate ones, then TOC order. Then up to CompleteSections sections: named places in
// the books' tables of contents and their alternate structures ("מנחה" →
// Siddur Ashkenaz - Weekday - Minchah; "בראשית ראשון" → the first aliyah of
// Bereshit).
func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	n := hebrew.NormalizeTitle(q)
	if n == "" || len(q) > ref.MaxLen {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "missing q, or one too long")
		return
	}
	limit := CompleteLimit
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = min(l, MaxSearchLimit)
	}
	out := []completion{}
	if rf, err := ref.Parse(s.c.Catalog, q); err == nil && (len(rf.Sections) > 0 || rf.Node != rf.Book.Root) {
		if _, _, err := rf.Slots(); err == nil {
			out = append(out, completion{Kind: "ref", Ref: rf.URL(), Title: rf.Human(), He: rf.Hebrew(), Book: rf.Book.Title})
		}
	}
	type cand struct{ book, rank int }
	best := map[int]int{}
	first, _ := slices.BinarySearchFunc(s.titles, n, func(t titleSuffix, n string) int { return strings.Compare(t.s, n) })
	for _, t := range s.titles[first:] {
		if !strings.HasPrefix(t.s, n) {
			break
		}
		if old, ok := best[int(t.book)]; !ok || int(t.rank) < old {
			best[int(t.book)] = int(t.rank)
		}
	}
	cands := make([]cand, 0, len(best))
	for b, rank := range best {
		cands = append(cands, cand{b, rank})
	}
	slices.SortFunc(cands, func(x, y cand) int { return cmp.Or(cmp.Compare(x.rank, y.rank), cmp.Compare(x.book, y.book)) })
	for _, c := range cands {
		if len(out) >= limit {
			break
		}
		b := s.c.Catalog.Books[c.book]
		out = append(out, completion{Kind: "book", Ref: ref.Ref{Book: b, Node: b.Root}.URL(), Title: b.Title, He: b.He, Book: b.Title})
	}
	out = append(out, s.completeSections(n, min(CompleteSections, 2*limit))...)
	s.json(w, r, map[string]any{"items": out})
}
