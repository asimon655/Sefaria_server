package api

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"sefaria/internal/catalog"
	"sefaria/internal/links"
	"sefaria/internal/ref"
)

// Link groups (SERVER_SPEC §6.3.5). Commentaries on the queried book come first,
// then targumim, then the target books' top categories in TOC order, then
// commentaries on other books that quote this text.
const (
	groupCommentary = "Commentary"
	groupQuoting    = "Quoting Commentary"
	groupTargum     = "Targum"
)

var groupHe = map[string]string{groupCommentary: "מפרשים", groupQuoting: "מפרשים מצטטים", groupTargum: "תרגומים", "Other": "אחר"}

// MaxTextLinks and MaxLinkSegments cap with_text responses.
const (
	MaxTextLinks    = 200
	MaxLinkSegments = 30
)

type linkIndex struct {
	book     map[*catalog.Book]int // position in catalog.Books (TOC order)
	catHe    map[string]string     // top category -> Hebrew name
	catOrder map[string]int        // top category -> TOC position
}

func newLinkIndex(c *catalog.Catalog, toc []byte) (*linkIndex, error) {
	li := &linkIndex{book: map[*catalog.Book]int{}, catHe: map[string]string{}, catOrder: map[string]int{}}
	for i, b := range c.Books {
		li.book[b] = i
	}
	var t struct {
		Tree []struct {
			En string `json:"en"`
			He string `json:"he"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(toc, &t); err != nil {
		return nil, err
	}
	for i, n := range t.Tree {
		li.catHe[n.En] = n.He
		li.catOrder[n.En] = i
	}
	return li, nil
}

func (li *linkIndex) group(src, dst *catalog.Book) string {
	switch strings.ToLower(dst.Dependence) {
	case "commentary":
		if slices.Contains(dst.BaseTextTitles, src.Title) {
			return groupCommentary
		}
		return groupQuoting
	case "targum":
		return groupTargum
	}
	if len(dst.Categories) > 0 {
		return dst.Categories[0]
	}
	return "Other"
}

func (li *linkIndex) groupOrder(g string) int {
	switch g {
	case groupCommentary:
		return 0
	case groupTargum:
		return 1
	case groupQuoting:
		return 1 << 20
	}
	if o, ok := li.catOrder[g]; ok {
		return 10 + o
	}
	return 1 << 19
}

type linkOut struct {
	Anchor string   `json:"anchor"`
	Ref    string   `json:"ref"`
	Human  string   `json:"human"`
	HeRef  string   `json:"he_ref"`
	Type   string   `json:"type,omitempty"`
	He     []string `json:"he,omitempty"`
	En     []string `json:"en,omitempty"`

	dstStart int
}

type linkBook struct {
	Title      string     `json:"title"`
	He         string     `json:"he"`
	Collective string     `json:"collective,omitempty"` // e.g. "Rashi" for every "Rashi on …" (the app pins by it)
	Count      int        `json:"count"`
	Links      []*linkOut `json:"links"`

	order int
}

type linkGroup struct {
	Category string      `json:"category"`
	En       string      `json:"en"`
	He       string      `json:"he"`
	Count    int         `json:"count"`
	Books    []*linkBook `json:"books"`
}

// overlapping returns the deduplicated link records touching slots [a, b) of
// book b. For segment queries, links anchored to a whole section are skipped:
// they belong to the section, not to each of its segments.
func (s *Server) overlapping(b *catalog.Book, start, end int, segmentQuery bool) []links.Rec {
	recs := s.c.Links.Overlapping(b.LinksOff, b.LinksN, b.LinksSpan, start, end)
	if segmentQuery {
		recs = slices.DeleteFunc(recs, links.Rec.SrcCoarse)
	}
	slices.SortFunc(recs, func(x, y links.Rec) int {
		return cmp.Or(cmp.Compare(x.DstBook, y.DstBook), cmp.Compare(x.DstStart, y.DstStart), cmp.Compare(x.DstEnd, y.DstEnd))
	})
	// one target reached from several segments of the range is listed once
	return slices.CompactFunc(recs, func(x, y links.Rec) bool {
		return x.DstBook == y.DstBook && x.DstStart == y.DstStart && x.DstEnd == y.DstEnd
	})
}

// GET /v1/links/{ref}?with_text=1&lang=he,en&book=<title>
func (s *Server) links(w http.ResponseWriter, r *http.Request) {
	rf, start, end, ok := s.parse(w, r, r.PathValue("ref"))
	if !ok {
		return
	}
	if end-start > MaxSegments {
		s.fail(w, r, http.StatusBadRequest, "too_large", "links are served for up to "+strconv.Itoa(MaxSegments)+" segments")
		return
	}
	q := r.URL.Query()
	var only *catalog.Book
	if t := q.Get("book"); t != "" {
		if only = s.c.Catalog.BookByTitle(t); only == nil {
			s.fail(w, r, http.StatusNotFound, "book_not_found", "unknown book "+strconv.Quote(t))
			return
		}
	}
	withText := q.Get("with_text") == "1"
	langs := strings.Split(cmpOr(q.Get("lang"), "he"), ",")

	src := rf.Book
	groups := map[string]*linkGroup{}
	books := map[*catalog.Book]*linkBook{}
	texts := 0
	segmentQuery := rf.Node.IsJagged() && len(rf.Sections) == len(rf.Node.AddressTypes)
	for _, rec := range s.overlapping(src, start, end, segmentQuery) {
		dst := s.c.Catalog.Books[rec.DstBook]
		if only != nil && dst != only {
			continue
		}
		g := s.li.group(src, dst)
		lg := groups[g]
		if lg == nil {
			he := groupHe[g]
			if he == "" {
				he = s.li.catHe[g]
			}
			lg = &linkGroup{Category: g, En: g, He: he}
			groups[g] = lg
		}
		lb := books[dst]
		if lb == nil {
			lb = &linkBook{Title: dst.Title, He: dst.He, Collective: dst.CollectiveTitle, order: int(rec.DstBook)}
			books[dst] = lb
			lg.Books = append(lg.Books, lb)
		}
		target := ref.FromSlots(dst, int(rec.DstStart), int(rec.DstEnd))
		lo := &linkOut{
			Anchor: ref.FromSlots(src, int(rec.SrcStart), int(rec.SrcEnd)).URL(),
			Ref:    target.URL(), Human: target.Human(), HeRef: target.Hebrew(), dstStart: int(rec.DstStart),
		}
		if t := rec.TypeID(); t < len(s.c.Catalog.LinkTypes) {
			lo.Type = s.c.Catalog.LinkTypes[t]
		}
		if withText && texts < MaxTextLinks {
			texts++
			e := min(int(rec.DstEnd), int(rec.DstStart)+MaxLinkSegments)
			for _, lang := range langs {
				if v := dst.DefaultVersion(lang); v != nil {
					segs := s.c.Segments(v, int(rec.DstStart), e)
					if lang == "he" {
						lo.He = segs
					} else if lang == "en" {
						lo.En = segs
					}
				}
			}
		}
		lb.Links = append(lb.Links, lo)
		lb.Count++
		lg.Count++
	}

	out := make([]*linkGroup, 0, len(groups))
	for _, g := range groups {
		slices.SortFunc(g.Books, func(x, y *linkBook) int { return cmp.Compare(x.order, y.order) })
		for _, b := range g.Books {
			slices.SortStableFunc(b.Links, func(x, y *linkOut) int { return cmp.Compare(x.dstStart, y.dstStart) })
		}
		out = append(out, g)
	}
	slices.SortFunc(out, func(x, y *linkGroup) int {
		return cmp.Or(cmp.Compare(s.li.groupOrder(x.Category), s.li.groupOrder(y.Category)), cmp.Compare(x.Category, y.Category))
	})
	s.json(w, r, map[string]any{"ref": rf.URL(), "groups": out})
}

// counts returns the number of links touching each slot of [start, end),
// matching what a segment query lists (section-level links are not counted).
func (s *Server) counts(b *catalog.Book, start, end int) []int {
	n := make([]int, end-start)
	for _, rec := range s.c.Links.Overlapping(b.LinksOff, b.LinksN, b.LinksSpan, start, end) {
		if rec.SrcCoarse() {
			continue
		}
		for slot := max(start, int(rec.SrcStart)); slot < min(end, int(rec.SrcEnd)); slot++ {
			n[slot-start]++
		}
	}
	return n
}

// GET /v1/linkcounts/{ref}: {"ref", "first", "counts": [...]} per segment.
func (s *Server) linkcounts(w http.ResponseWriter, r *http.Request) {
	rf, start, end, ok := s.parse(w, r, r.PathValue("ref"))
	if !ok {
		return
	}
	if end-start > MaxSegments {
		s.fail(w, r, http.StatusBadRequest, "too_large", "counts are served for up to "+strconv.Itoa(MaxSegments)+" segments")
		return
	}
	first := 1
	if seg := ref.At(rf.Book, start); len(seg.Sections) > 0 {
		first = seg.Number()
	}
	s.json(w, r, map[string]any{"ref": rf.URL(), "first": first, "counts": s.counts(rf.Book, start, end)})
}
