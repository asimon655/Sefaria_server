package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"sefaria/internal/catalog"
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
	categories map[string][]run
}

// newSearchIndex maps the index's book order onto the catalog; an index from
// another build (a title the catalog lacks) is an error.
func newSearchIndex(ix *search.Index, c *catalog.Catalog) (*searchIndex, error) {
	si := &searchIndex{Index: ix, pos: map[*catalog.Book]int{}, categories: map[string][]run{}}
	for p, t := range ix.Books {
		b := c.BookByTitle(t)
		if b == nil || b.Title != t {
			return nil, fmt.Errorf("search.sqlite: book %q is not in the catalog (index from another build?)", t)
		}
		si.pos[b] = p
		si.books = append(si.books, b)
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
}

type searchResult struct {
	Lang string      `json:"lang"`
	Hits []searchHit `json:"hits"`
	Next string      `json:"next,omitempty"` // cursor of the next page
}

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
	runs := []run{{0, len(s.ix.books)}}
	if t := q.Get("book"); t != "" {
		b := s.c.Catalog.BookByTitle(t)
		if b == nil {
			s.fail(w, r, http.StatusNotFound, "ref_not_found", "no book "+t)
			return
		}
		p, ok := s.ix.pos[b]
		if !ok {
			s.fail(w, r, http.StatusNotFound, "ref_not_found", "book not indexed: "+t)
			return
		}
		runs = []run{{p, p + 1}}
	} else if c := q.Get("category"); c != "" {
		var ok bool
		if runs, ok = s.ix.categories[c]; !ok {
			s.fail(w, r, http.StatusNotFound, "not_found", "no category "+c)
			return
		}
	}
	after := int64(-1)
	if cur := q.Get("cursor"); cur != "" {
		n, err := strconv.ParseInt(cur, 36, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "bad_param", "bad cursor")
			return
		}
		after = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	// The runs in order, from the cursor on, until the page is full.
	var ids []int64
	for _, rn := range runs {
		lo, hi := search.RowID(rn.lo, 0), search.RowID(rn.hi, 0)
		if after >= hi {
			continue
		}
		batch, err := s.ix.Search(ctx, lang, terms, max(after, lo-1), hi, limit-len(ids))
		if err != nil {
			s.fail(w, r, http.StatusServiceUnavailable, "search_failed", err.Error())
			return
		}
		ids = append(ids, batch...)
		if len(ids) == limit {
			break
		}
	}
	res := searchResult{Lang: lang, Hits: make([]searchHit, 0, len(ids))}
	for _, id := range ids {
		p, slot := search.SplitRowID(id)
		b := s.ix.books[p]
		rf := ref.At(b, slot)
		text := ""
		if v := b.DefaultVersion(lang); v != nil {
			text = s.c.Segments(v, slot, slot+1)[0]
		}
		res.Hits = append(res.Hits, searchHit{Ref: rf.URL(), Human: rf.Human(), HeRef: rf.Hebrew(), Book: b.Title, Snippet: search.Snippet(text, terms)})
	}
	if len(ids) == limit {
		res.Next = strconv.FormatInt(ids[len(ids)-1], 36)
	}
	s.json(w, r, res)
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
