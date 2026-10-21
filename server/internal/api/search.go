package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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
	Match   string `json:"match"` // exact, prefix or form (SERVER_SPEC §6.6a)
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
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	res := searchResult{Lang: lang, Hits: []searchHit{}}
	var err error
	if order == "rank" {
		err = s.rankedPage(ctx, &res, lang, clauses, runs, q.Get("cursor"), limit)
	} else {
		err = s.libraryPage(ctx, &res, lang, clauses, exact, runs, q.Get("cursor"), limit)
	}
	if errors.Is(err, errBadCursor) {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "bad cursor")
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
// (K in SERVER_SPEC §6.6a) or has verified RankTokens tokens, whichever comes
// first: verifying is most of its time, and long segments cost more. They are
// taken bucket by bucket, so when a query has more, the most linked segments
// are the ones ranked. Both limits depend only on the build and the query, so
// every page of a query sees the same ranking.
const (
	RankLimit  = 2000
	RankTokens = 100_000
)

type candidate struct {
	id  int64
	hit search.Hit
	n   int // tokens
	sc  float64
}

// rankedPage scores up to RankLimit verified candidates and returns the page
// at the cursor, an offset into the ranking ("r<base 36>").
func (s *Server) rankedPage(ctx context.Context, res *searchResult, lang string, q []search.Clause, runs []run, cursor string, limit int) error {
	offset := 0
	if cursor != "" {
		n, err := strconv.ParseInt(strings.TrimPrefix(cursor, "r"), 36, 64)
		if err != nil || !strings.HasPrefix(cursor, "r") || n < 0 {
			return errBadCursor
		}
		offset = int(n)
	}
	expr := search.Expr(q)
	var cands []candidate
	tokens := 0
collect:
	for b := range search.Buckets {
		for _, rn := range runs {
			from, hi := search.InBucket(b, search.RowID(rn.lo, 0))-1, search.InBucket(b, search.RowID(rn.hi, 0))
			for {
				ids, err := s.ix.SearchExpr(ctx, lang, expr, from, hi, searchBatch)
				if err != nil {
					return err
				}
				for _, c := range s.verify(lang, ids, q) {
					if c.n > 0 {
						cands = append(cands, c)
						tokens += c.n
						if len(cands) == RankLimit || tokens >= RankTokens {
							break collect
						}
					}
				}
				if len(ids) < searchBatch {
					break
				}
				from = ids[len(ids)-1]
			}
		}
	}
	idf, err := s.clauseIDF(ctx, lang, q)
	if err != nil {
		return err
	}
	for i := range cands {
		c := &cands[i]
		p, slot := search.SplitRowID(c.id)
		b := s.ix.books[p]
		links := int(s.slotLinks[s.ix.catIndex[p]][slot])
		c.sc = search.Score(search.Scored{Hit: c.hit, Tokens: c.n, Links: links, Text: !search.IsDependent(b)}, q, idf, s.ix.AvgLen[lang], search.DefaultWeights)
	}
	slices.SortStableFunc(cands, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.sc, a.sc), cmp.Compare(search.Place(a.id), search.Place(b.id)))
	})
	res.Total = len(cands)
	for i := offset; i < len(cands) && i < offset+limit; i++ {
		res.Hits = append(res.Hits, s.hit(lang, cands[i].id, cands[i].hit, q))
	}
	if offset+limit < len(cands) {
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
				res.Hits = append(res.Hits, s.hit(lang, id, h, q))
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
func (s *Server) inPlaceOrder(ctx context.Context, lang, expr string, after, before int64, fn func(id int64) bool) error {
	type stream struct {
		buf  []int64
		from int64
		done bool
	}
	var st [search.Buckets]stream
	for b := range st {
		st[b].from = search.InBucket(b, after)
	}
	for {
		best := -1
		for b := range st {
			x := &st[b]
			if len(x.buf) == 0 && !x.done {
				ids, err := s.ix.SearchExpr(ctx, lang, expr, x.from, search.InBucket(b, before), searchBatch)
				if err != nil {
					return err
				}
				x.buf, x.done = ids, len(ids) < searchBatch
				if len(ids) > 0 {
					x.from = ids[len(ids)-1]
				}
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
		if !fn(id) {
			return nil
		}
	}
}

func (s *Server) segment(lang string, id int64) string {
	p, slot := search.SplitRowID(id)
	return s.c.Segments(s.ix.books[p].DefaultVersion(lang), slot, slot+1)[0]
}

func (s *Server) hit(lang string, id int64, h search.Hit, q []search.Clause) searchHit {
	p, slot := search.SplitRowID(id)
	b := s.ix.books[p]
	rf := ref.At(b, slot)
	return searchHit{Ref: rf.URL(), Human: rf.Human(), HeRef: rf.Hebrew(), Book: b.Title,
		Snippet: search.Snippet(s.segment(lang, id), q), Match: h.Kind.String()}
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
	return runs, ""
}

// ---- /v1/complete ----

type completion struct {
	Kind  string `json:"kind"` // "ref" (the query parses as a ref) or "book"
	Ref   string `json:"ref"`
	Title string `json:"title"`
	He    string `json:"he"`
	Book  string `json:"book"`
}

// titleEntry is one searchable title of a book, normalised like refs are.
type titleEntry struct {
	norm    string
	book    int
	primary bool
}

func titleEntries(c *catalog.Catalog) []titleEntry {
	var ts []titleEntry
	for i, b := range c.Books {
		ts = append(ts, titleEntry{hebrew.NormalizeTitle(b.Title), i, true}, titleEntry{hebrew.NormalizeTitle(b.He), i, true})
		for _, t := range b.AltTitles {
			ts = append(ts, titleEntry{hebrew.NormalizeTitle(t), i, false})
		}
	}
	return ts
}

// complete suggests a ref (when q parses as one) and then books whose title
// starts with q, then books with a word of a title starting with q
// ("Orach" → Shulchan Arukh, Orach Chayim). Primary titles rank above
// alternate ones, then TOC order.
func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	n := hebrew.NormalizeTitle(q)
	if n == "" {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "missing q")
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
	for _, t := range s.titles {
		rank := -1
		switch {
		case strings.HasPrefix(t.norm, n):
			rank = 0
		case strings.Contains(t.norm, " "+n):
			rank = 2
		default:
			continue
		}
		if !t.primary {
			rank++
		}
		if old, ok := best[t.book]; !ok || rank < old {
			best[t.book] = rank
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
	s.json(w, r, map[string]any{"items": out})
}
