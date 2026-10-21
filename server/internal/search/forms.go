package search

import (
	"bufio"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// The Hebrew forms table (docs/SERVER_SPEC.md §6.6a) tells which other words a
// Hebrew query word also matches: its prefix forms (בשבת, השבת for שבת) and,
// on request, the other forms of its headwords (אומר, ויאמר for אמר). It is
// built from Sefaria's word_form and lexicon_entry data only.

// MinShare is the part of a form's reading weight that must agree before the
// form counts: a prefix form must mostly read as prefix + the query word, and a
// word's dominant headwords are those carrying at least this part of its weight.
const MinShare = 0.5

// Readings maps a normalised form to its headwords (normalised, words joined by
// "_") and the weight of each reading: the refs the dump gives for it.
type Readings map[string]map[string]float64

// Add records weight w for reading form as head.
func (r Readings) Add(form, head string, w float64) {
	if form == "" || head == "" {
		return
	}
	m := r[form]
	if m == nil {
		m = map[string]float64{}
		r[form] = m
	}
	m[head] += w
}

// SingleWord normalises s as one search word; ok is false if it is several words.
func SingleWord(s string) (w string, ok bool) {
	w = Normalize(s)
	return w, w != "" && !strings.Contains(w, " ")
}

// Headword normalises a dictionary headword: words joined by "_", with
// trailing homograph markers (ᴵ, ii, ²) dropped.
func Headword(s string) string {
	toks := strings.Fields(Normalize(s))
	for len(toks) > 0 && !IsHebrew(toks[len(toks)-1]) {
		toks = toks[:len(toks)-1]
	}
	return strings.Join(toks, "_")
}

// PrefixChains are the letter sequences that can precede a Hebrew word: an
// optional ו, then optional ש, כש, מש or ד, then optional ב, כ, ל or מ, then
// an optional ה.
var PrefixChains = func() map[string]bool {
	m := map[string]bool{}
	for _, a := range []string{"", "ו"} {
		for _, b := range []string{"", "ש", "כש", "מש", "ד"} {
			for _, c := range []string{"", "ב", "כ", "ל", "מ"} {
				for _, d := range []string{"", "ה"} {
					if p := a + b + c + d; p != "" {
						m[p] = true
					}
				}
			}
		}
	}
	return m
}()

// FormEntry is a query word's line in the table.
type FormEntry struct {
	Prefix []string // prefix forms, sorted
	Heads  []string // dominant headwords, sorted
}

// Forms is the Hebrew forms table.
type Forms struct {
	Words  map[string]*FormEntry
	Groups map[string][]string // headword -> corpus words it dominates, sorted
}

func (r Readings) total(f string) float64 {
	var t float64
	for _, w := range r[f] {
		t += w
	}
	return t
}

// dominant returns the headwords carrying at least MinShare of f's weight.
func (r Readings) dominant(f string) []string {
	t := r.total(f)
	var out []string
	for h, w := range r[f] {
		if w >= MinShare*t {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// BuildForms computes the table for the words inCorpus accepts. Only words with
// readings take part: a word the data doesn't know matches exactly only.
func BuildForms(r Readings, inCorpus func(string) bool) *Forms {
	t := &Forms{Words: map[string]*FormEntry{}, Groups: map[string][]string{}}
	entry := func(q string) *FormEntry {
		e := t.Words[q]
		if e == nil {
			e = &FormEntry{}
			t.Words[q] = e
		}
		return e
	}
	for f, heads := range r {
		if !inCorpus(f) {
			continue
		}
		// f = P + q: does f mostly read as a headword of q?
		for i := range f {
			if i == 0 || !PrefixChains[f[:i]] {
				continue
			}
			q := f[i:]
			if utf8.RuneCountInString(q) < 2 || r[q] == nil || !inCorpus(q) {
				continue
			}
			var shared float64
			for h, w := range heads {
				if h != f && r[q][h] > 0 {
					shared += w
				}
			}
			if shared >= MinShare*r.total(f) {
				entry(q).Prefix = append(entry(q).Prefix, f)
			}
		}
		dom := r.dominant(f)
		if len(dom) > 0 {
			entry(f).Heads = dom
		}
		for _, h := range dom {
			t.Groups[h] = append(t.Groups[h], f)
		}
	}
	for _, e := range t.Words {
		slices.Sort(e.Prefix)
	}
	for _, g := range t.Groups {
		slices.Sort(g)
	}
	return t
}

// WriteTSV writes the table as sorted lines: "word<TAB>prefix forms<TAB>
// dominant headwords" and, for each headword, "=headword<TAB>words". Fields
// hold space-separated words; "=" sorts before every Hebrew letter.
func (t *Forms) WriteTSV(w io.Writer) error {
	var lines []string
	for q, e := range t.Words {
		lines = append(lines, q+"\t"+strings.Join(e.Prefix, " ")+"\t"+strings.Join(e.Heads, " "))
	}
	for h, g := range t.Groups {
		lines = append(lines, "="+h+"\t"+strings.Join(g, " "))
	}
	slices.Sort(lines)
	bw := bufio.NewWriter(w)
	for _, l := range lines {
		bw.WriteString(l)
		bw.WriteByte('\n')
	}
	return bw.Flush()
}

// ReadForms reads a table written by WriteTSV.
func ReadForms(r io.Reader) (*Forms, error) {
	t := &Forms{Words: map[string]*FormEntry{}, Groups: map[string][]string{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		f := strings.Split(sc.Text(), "\t")
		switch {
		case len(f) == 2 && strings.HasPrefix(f[0], "="):
			t.Groups[f[0][1:]] = strings.Fields(f[1])
		case len(f) == 3:
			t.Words[f[0]] = &FormEntry{Prefix: strings.Fields(f[1]), Heads: strings.Fields(f[2])}
		default:
			return nil, fmt.Errorf("forms line %d: %d fields", n, len(f))
		}
	}
	return t, sc.Err()
}

// Expand returns the forms a query word also matches, without the word itself:
// its prefix forms and, if all, the other words of its dominant headwords with
// their prefix forms. kind[f] is "prefix" or "form".
func (t *Forms) Expand(q string, all bool) (kind map[string]string) {
	kind = map[string]string{}
	e := t.Words[q]
	if e == nil {
		return kind
	}
	for _, f := range e.Prefix {
		kind[f] = "prefix"
	}
	if !all {
		return kind
	}
	for _, h := range e.Heads {
		for _, g := range t.Groups[h] {
			if g == q {
				continue
			}
			if _, ok := kind[g]; !ok {
				kind[g] = "form"
			}
			if ge := t.Words[g]; ge != nil {
				for _, f := range ge.Prefix {
					if _, ok := kind[f]; !ok && f != q {
						kind[f] = "form"
					}
				}
			}
		}
	}
	return kind
}

// SortedForms returns the forms of an Expand result (or Word.Forms) in sorted order.
func SortedForms[V any](kind map[string]V) []string {
	return slices.Sorted(maps.Keys(kind))
}
