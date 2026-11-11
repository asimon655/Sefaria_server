package search

import (
	"strings"

	"sefaria/internal/assert"
)

// The matcher is the last word on a hit (docs/SERVER_SPEC.md §6.6): the index
// (FTS5 on the server, block indexes on the phone) only proposes candidate
// segments, and Match decides, the same way on both sides (the app ports this
// file and checks it against testdata/match.tsv).

// Kind is how a query word matched: the word itself, one of its prefix forms,
// or another form of its headwords. A lower Kind is a better match.
type Kind int8

const (
	Exact Kind = iota
	PrefixForm
	OtherForm
)

func (k Kind) String() string {
	return [...]string{"exact", "prefix", "form"}[k]
}

// A Word is one query word and the tokens it matches.
type Word struct {
	Text   string
	Prefix bool            // word*: any token that starts with Text
	Forms  map[string]Kind // other tokens it matches, from the forms table
}

func (w Word) match(tok string) (Kind, bool) {
	if tok == w.Text || w.Prefix && strings.HasPrefix(tok, w.Text) {
		return Exact, true
	}
	k, ok := w.Forms[tok]
	return k, ok
}

// A Clause is one query term: a word, or a phrase whose words must be adjacent
// and in order. Every clause must match.
type Clause []Word

// Expansion says which forms a query uses.
type Expansion struct {
	Off  bool            // exact words only
	All  bool            // also the other forms of the words' headwords
	Drop map[string]bool // forms the user turned off
}

// Expand turns parsed terms into clauses, adding each word's forms from f (nil
// for none). A word* matches as a prefix and takes no forms, and in a phrase
// only the first word takes forms: Hebrew prefixes attach to a phrase's first
// word (ובית המקדש), and the index finds a phrase with few alternatives fast.
func Expand(terms []Term, f *Forms, x Expansion) []Clause {
	var q []Clause
	for _, t := range terms {
		c := make(Clause, len(t.Tokens))
		for i, tok := range t.Tokens {
			w := Word{Text: Fold(tok), Prefix: t.Prefix && i == len(t.Tokens)-1}
			if i == 0 && !w.Prefix && !x.Off && f != nil {
				for form, kind := range f.Expand(tok, x.All) {
					if x.Drop[form] {
						continue
					}
					if w.Forms == nil {
						w.Forms = map[string]Kind{}
					}
					w.Forms[form] = OtherForm
					if kind == "prefix" {
						w.Forms[form] = PrefixForm
					}
				}
			}
			c[i] = w
		}
		q = append(q, c)
	}
	return q
}

// ClauseHit is where a clause matched: the token positions where its
// occurrences start, and its best Kind.
type ClauseHit struct {
	Kind Kind
	Pos  []int
}

// Hit is a verified match: one ClauseHit per clause, and the hit's Kind, the
// worst of the clauses' best kinds (a hit is exact only if every clause
// matched exactly somewhere).
type Hit struct {
	Kind    Kind
	Clauses []ClauseHit
}

// Tokens splits a segment (HTML) into the tokens Match works on: normalised,
// and with Latin diacritics folded, as the index's tokenizer folds them.
func Tokens(segment string) []string {
	toks := strings.Fields(Normalize(segment))
	for i, t := range toks {
		toks[i] = Fold(t)
	}
	return toks
}

// Match reports whether tokens (from Tokens) match every clause of q.
func Match(tokens []string, q []Clause) (Hit, bool) {
	h := Hit{Clauses: make([]ClauseHit, len(q))}
	for ci, c := range q {
		ch := ClauseHit{Kind: OtherForm + 1}
		for s := 0; s+len(c) <= len(tokens); s++ {
			worst := Exact
			ok := true
			for k, w := range c {
				kind, m := w.match(tokens[s+k])
				if !m {
					ok = false
					break
				}
				worst = max(worst, kind)
			}
			if ok {
				ch.Pos = append(ch.Pos, s)
				ch.Kind = min(ch.Kind, worst)
			}
		}
		if ch.Pos == nil {
			return Hit{}, false
		}
		h.Clauses[ci] = ch
		h.Kind = max(h.Kind, ch.Kind)
	}
	return h, true
}

// Expr is the FTS5 MATCH expression that finds candidates for q: the AND of
// its clauses, each an FTS5 phrase, or for a clause with forms (on its first
// word, see Expand) an OR of the phrases its forms make. Tokens hold only
// letters and digits, so quoting is safe.
func Expr(q []Clause) string {
	var parts []string
	for _, c := range q {
		assert.That(len(c) > 0, "an empty clause in %v", q)
		if assert.On {
			for i, w := range c {
				assert.That(w.Text != "" && !strings.ContainsAny(w.Text, "\" *"), "query word %q would break the index expression", w.Text)
				assert.That(i == 0 || len(w.Forms) == 0, "%q takes forms, but only a clause's first word may", w.Text)
				assert.That(!w.Prefix || i == len(c)-1, "%q is a prefix, but only a clause's last word may be", w.Text)
			}
		}
		rest := ""
		for _, w := range c[1:] {
			rest += " " + w.Text
		}
		star := ""
		if c[len(c)-1].Prefix {
			star = "*"
		}
		alts := []string{`"` + c[0].Text + rest + `"` + star}
		for _, f := range SortedForms(c[0].Forms) {
			alts = append(alts, `"`+f+rest+`"`+star)
		}
		if len(alts) == 1 {
			parts = append(parts, alts[0])
		} else {
			parts = append(parts, "("+strings.Join(alts, " OR ")+")")
		}
	}
	return strings.Join(parts, " AND ")
}

// ParseExpansion reads the options column of testdata/match.tsv: "-", "off",
// "all" or "drop=w1,w2".
func ParseExpansion(s string) Expansion {
	switch {
	case s == "off":
		return Expansion{Off: true}
	case s == "all":
		return Expansion{All: true}
	case strings.HasPrefix(s, "drop="):
		x := Expansion{Drop: map[string]bool{}}
		for _, w := range strings.Split(s[len("drop="):], ",") {
			x.Drop[Normalize(w)] = true
		}
		return x
	}
	return Expansion{}
}
