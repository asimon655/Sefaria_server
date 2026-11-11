package api

import (
	"cmp"
	"math/bits"
	"slices"
	"strings"

	"sefaria/internal/catalog"
	"sefaria/internal/hebrew"
	"sefaria/internal/ref"
)

// A sectionEntry is a named place inside a book that completion can offer: a
// node of the schema (Siddur Ashkenaz, Weekday, Minchah), a node of an
// alternate structure (the parasha Bereshit), or an aliyah of a parasha.
// own holds the words of its own name; ctx the words of its book and of the
// nodes above it, so "סידור אשכנז מנחה" finds the Minchah of that siddur.
type sectionEntry struct {
	own   []string
	ctx   [][]string
	book  int
	depth int
	ref   string
	en    string // "Siddur Ashkenaz - Weekday - Minchah"
	he    string
}

// Aliyot by position (a parasha's refs), as Sefaria names them.
var aliyot = [7][2]string{
	{"Rishon", "ראשון"}, {"Sheni", "שני"}, {"Shlishi", "שלישי"}, {"Revi'i", "רביעי"},
	{"Chamishi", "חמישי"}, {"Shishi", "שישי"}, {"Shvi'i", "שביעי"},
}

func words(names ...string) []string {
	var out []string
	for _, n := range names {
		out = append(out, strings.Fields(hebrew.NormalizeTitle(n))...)
	}
	return out
}

// label is a node's name in one language, the other where it has none.
// Names are trimmed and their runs of spaces (and stray newlines) made one space.
func label(primary, fallback string) string {
	return cmp.Or(strings.Join(strings.Fields(primary), " "), strings.Join(strings.Fields(fallback), " "))
}

func sectionEntries(c *catalog.Catalog) []sectionEntry {
	var out []sectionEntry
	seen := map[string]bool{}
	add := func(e sectionEntry) {
		k := c.Books[e.book].Title + "|" + e.ref
		if e.ref == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, e)
	}
	for bi, b := range c.Books {
		bw := words(append([]string{b.Title, b.He}, b.AltTitles...)...)
		// the schema: every named node with text; default nodes have no name of their own
		var walk func(n *catalog.Node, ctx [][]string, en, he []string, depth int)
		walk = func(n *catalog.Node, ctx [][]string, en, he []string, depth int) {
			for _, ch := range n.Children {
				if ch.SlotEnd == ch.SlotStart {
					continue
				}
				if ch.Default {
					walk(ch, ctx, en, he, depth)
					continue
				}
				own := words(append([]string{ch.En, ch.He}, ch.AltTitles...)...)
				cen := append(slices.Clip(en), label(ch.En, ch.He))
				che := append(slices.Clip(he), label(ch.He, ch.En))
				if len(own) > 0 {
					add(sectionEntry{own: own, ctx: ctx, book: bi, depth: depth,
						ref: ref.Ref{Book: b, Node: ch}.URL(), en: strings.Join(cen, " - "), he: strings.Join(che, " - ")})
				}
				walk(ch, append(slices.Clip(ctx), own), cen, che, depth+1)
			}
		}
		walk(b.Root, [][]string{bw}, []string{b.Title}, []string{label(b.He, b.Title)}, 0)

		// the alternate structures; a parasha is "Parashat Bereshit", its refs the aliyot
		keys := make([]string, 0, len(b.AltStructs))
		for k := range b.AltStructs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			parasha := k == "Parasha"
			var alt func(nodes []*catalog.AltNode, ctx [][]string, en, he []string, depth int)
			alt = func(nodes []*catalog.AltNode, ctx [][]string, en, he []string, depth int) {
				for _, n := range nodes {
					nen, nhe := n.En, n.He
					if parasha && len(n.Children) == 0 && nen != "" {
						nen = "Parashat " + nen
						if nhe != "" {
							nhe = "פרשת " + nhe
						}
					}
					own := words(nen, nhe)
					if len(own) == 0 { // unnamed: its children are named by what's above
						alt(n.Children, ctx, en, he, depth)
						continue
					}
					cen := append(slices.Clip(en), label(nen, nhe))
					che := append(slices.Clip(he), label(nhe, nen))
					add(sectionEntry{own: own, ctx: ctx, book: bi, depth: depth,
						ref: n.Ref, en: strings.Join(cen, " - "), he: strings.Join(che, " - ")})
					sub := append(slices.Clip(ctx), own)
					if parasha && len(n.Refs) == len(aliyot) {
						for i, r := range n.Refs {
							a := aliyot[i]
							add(sectionEntry{own: words(a[0], a[1]), ctx: sub, book: bi, depth: depth + 1,
								ref: r, en: strings.Join(append(slices.Clip(cen), a[0]), " - "), he: strings.Join(append(slices.Clip(che), a[1]), " - ")})
						}
					}
					alt(n.Children, sub, cen, che, depth+1)
				}
			}
			alt(b.AltStructs[k], [][]string{bw}, []string{b.Title}, []string{label(b.He, b.Title)}, 0)
		}
	}
	return out
}

// A sectionScore says how closely a section matches the query; lower is
// better, field by field.
type sectionScore struct {
	extra int // words of its own name that no query word starts
	far   int // for words matched above it: how far up (its parent 1, the book's names the most)
	mixed int // 1 when some words matched above it
}

// match scores the section for the query words, false when they don't match:
// every word must start a word of its name or of a name above it, and at least
// one must be in its own name, or "Genesis" would list every parasha.
func (e *sectionEntry) match(qw []string) (sectionScore, bool) {
	var sc sectionScore
	// which words of its own name a query word starts: a bit each (names of more
	// than 64 words count the rest as unmatched, which only ranks them lower)
	var used uint64
	inOwn := false
	for _, w := range qw {
		hit := false
		for i, o := range e.own {
			if strings.HasPrefix(o, w) {
				hit = true
				if i < 64 {
					used |= 1 << i
				}
			}
		}
		if hit {
			inOwn = true
			continue
		}
		up := -1
		for i := len(e.ctx) - 1; i >= 0; i-- {
			if hasPrefix(e.ctx[i], w) {
				up = len(e.ctx) - i
				break
			}
		}
		if up < 0 {
			return sc, false
		}
		sc.far += up
		sc.mixed = 1
	}
	sc.extra = len(e.own) - bits.OnesCount64(used)
	return sc, inOwn
}

// A sectionIndex finds the sections with a word of their own name starting
// with a given prefix, without reading every section: the distinct words in
// order, and for each the sections that have it (ascending).
type sectionIndex struct {
	words []string
	posts [][]int32
}

func newSectionIndex(es []sectionEntry) sectionIndex {
	by := map[string][]int32{}
	for i := range es {
		for _, w := range es[i].own {
			if p := by[w]; len(p) == 0 || p[len(p)-1] != int32(i) {
				by[w] = append(p, int32(i))
			}
		}
	}
	ix := sectionIndex{words: make([]string, 0, len(by))}
	for w := range by {
		ix.words = append(ix.words, w)
	}
	slices.Sort(ix.words)
	ix.posts = make([][]int32, len(ix.words))
	for i, w := range ix.words {
		ix.posts[i] = slices.Clip(by[w])
	}
	return ix
}

// candidates marks in set (a bit per section) the sections with a word of
// their own name starting with any of the query words: the only ones that can
// match, as a match needs a word in the section's own name.
func (ix *sectionIndex) candidates(qw []string, set []uint64) {
	for _, w := range qw {
		i, _ := slices.BinarySearch(ix.words, w)
		for ; i < len(ix.words) && strings.HasPrefix(ix.words[i], w); i++ {
			for _, s := range ix.posts[i] {
				set[s>>6] |= 1 << (s & 63)
			}
		}
	}
}

func dependent(b *catalog.Book) int {
	if b.Dependence != "" {
		return 1
	}
	return 0
}

func hasPrefix(ws []string, p string) bool {
	for _, w := range ws {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// completeSections returns up to limit sections for the normalised query n:
// the closest names first (sectionScore), then texts before commentaries,
// library order, shallower before deeper. A book gives at most perBook of them
// while others have matches, so one book's many chapters don't fill the list.
func (s *Server) completeSections(n string, limit int) []completion {
	const perBook = 3
	qw := strings.Fields(n)
	type cand struct {
		i  int
		sc sectionScore
	}
	set := make([]uint64, (len(s.sections)+63)/64)
	s.sectionIx.candidates(qw, set)
	var cs []cand
	for wi, word := range set {
		for ; word != 0; word &= word - 1 {
			i := wi<<6 + bits.TrailingZeros64(word)
			if sc, ok := s.sections[i].match(qw); ok {
				cs = append(cs, cand{i, sc})
			}
		}
	}
	books := s.c.Catalog.Books
	before := func(x, y cand) bool {
		a, b := &s.sections[x.i], &s.sections[y.i]
		return cmp.Or(
			cmp.Compare(x.sc.extra, y.sc.extra),
			cmp.Compare(x.sc.far, y.sc.far),
			cmp.Compare(x.sc.mixed, y.sc.mixed),
			cmp.Compare(dependent(books[a.book]), dependent(books[b.book])),
			cmp.Compare(a.book, b.book),
			cmp.Compare(a.depth, b.depth),
			cmp.Compare(x.i, y.i),
		) < 0
	}
	// A letter or two match tens of thousands of sections and the list shows
	// twenty: a heap gives the best in order without sorting the rest.
	down := func(i int) {
		for {
			m := i
			if l := 2*i + 1; l < len(cs) && before(cs[l], cs[m]) {
				m = l
			}
			if r := 2*i + 2; r < len(cs) && before(cs[r], cs[m]) {
				m = r
			}
			if m == i {
				return
			}
			cs[i], cs[m] = cs[m], cs[i]
			i = m
		}
	}
	for i := len(cs)/2 - 1; i >= 0; i-- {
		down(i)
	}
	var pick, rest []int
	per := map[int]int{}
	for len(cs) > 0 && len(pick) < limit {
		c := cs[0]
		cs[0] = cs[len(cs)-1]
		cs = cs[:len(cs)-1]
		down(0)
		if b := s.sections[c.i].book; per[b] < perBook {
			per[b]++
			pick = append(pick, c.i)
		} else if len(rest) < limit {
			rest = append(rest, c.i)
		}
	}
	pick = append(pick, rest[:min(len(rest), limit-len(pick))]...)
	out := []completion{}
	for _, i := range pick[:min(len(pick), limit)] {
		e := &s.sections[i]
		out = append(out, completion{Kind: "section", Ref: e.ref, Title: e.en, He: e.he, Book: books[e.book].Title})
	}
	return out
}
