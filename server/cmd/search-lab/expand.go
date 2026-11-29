package main

import (
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"sefaria/internal/search"
)

// Expander turns parsed terms into clauses: which other tokens a query word
// also matches. As in search.Expand, only a clause's first word takes forms.
type Expander struct {
	// Mode: "off" (exact), "prefix" (the lexicon's prefix forms: production),
	// "all" (all forms of the headwords), "naive" (any legal prefix chain +
	// the word, no lexicon), "hybrid" (the lexicon's prefix forms for a word
	// it knows, naive chains for one it doesn't: names, Aramaic, later words).
	Mode  string
	Forms *search.Forms
	// Vocab, if set, adds spelling variants at query time: words of the
	// library whose Key equals the query word's (or a prefixed form's) Key.
	Vocab map[string][]string
	Key   func(string) string
	Fold  func(string) string // the strategy's token fold, for generated forms
	// Marks: the text keeps gershayim (רש״י); a query word typed without
	// them also matches its marked spellings, as exact matches.
	Marks bool
}

func (e *Expander) Expand(terms []search.Term) []search.Clause {
	var q []search.Clause
	for _, t := range terms {
		c := make(search.Clause, len(t.Tokens))
		for i, tok := range t.Tokens {
			w := search.Word{Text: tok, Prefix: t.Prefix && i == len(t.Tokens)-1}
			if !w.Prefix && e.Mode != "off" {
				// Prefixes attach to a clause's first word only; spelling
				// variants and gershayim apply to every word.
				w.Forms = e.forms(tok, i == 0)
			}
			c[i] = w
		}
		q = append(q, c)
	}
	return q
}

func (e *Expander) forms(tok string, first bool) map[string]search.Kind {
	out := map[string]search.Kind{}
	add := func(f string, k search.Kind) {
		if f == tok || f == "" {
			return
		}
		if old, ok := out[f]; !ok || k < old {
			out[f] = k
		}
	}
	if rs := []rune(tok); e.Marks && search.IsHebrew(tok) && !strings.ContainsAny(tok, "״׳") && len(rs) >= 2 && len(rs) <= 6 {
		for i := 1; i < len(rs); i++ {
			add(string(rs[:i])+"״"+string(rs[i:]), search.Exact)
		}
		add(tok+"׳", search.Exact)
	}
	known := e.Forms != nil && e.Forms.Words[tok] != nil
	mode := e.Mode
	if !first {
		mode = "none"
	}
	switch mode {
	case "prefix", "all", "hybrid":
		if e.Forms != nil {
			for f, kind := range e.Forms.Expand(tok, e.Mode == "all") {
				if kind == "prefix" {
					add(f, search.PrefixForm)
				} else {
					add(f, search.OtherForm)
				}
			}
		}
	}
	naive := mode == "naive" || mode == "hybrid" && !known
	if naive && search.IsHebrew(tok) && utf8.RuneCountInString(tok) >= 2 {
		for p := range search.PrefixChains {
			add(e.fold(p+tok), search.PrefixForm)
		}
	}
	// Spelling variants: the library's words with the same ו/י-less
	// skeleton, for a skeleton of 3 letters or more (ים/יום and חם/חיים
	// are different words). Then the lexicon's prefix forms of each
	// variant (תפלה → התפלה when only תפילה was typed), and the variants of
	// the word's own prefix forms.
	if e.Vocab != nil && search.IsHebrew(tok) && utf8.RuneCountInString(e.Key(tok)) >= 3 {
		pre := []string{}
		for f, k := range out {
			if k == search.PrefixForm {
				pre = append(pre, f)
			}
		}
		for _, v := range e.Vocab[e.Key(tok)] {
			add(v, search.OtherForm)
			if first && e.Forms != nil && mode != "none" {
				if fe := e.Forms.Words[v]; fe != nil {
					// not into pre: one hop only (דובר → מדובר → מדבר "desert" is two)
					for _, f := range fe.Prefix {
						add(f, search.OtherForm)
					}
				}
			}
		}
		for _, f := range pre {
			for _, v := range e.Vocab[e.Key(f)] {
				add(v, search.OtherForm)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (e *Expander) fold(s string) string {
	if e.Fold == nil {
		return s
	}
	return e.Fold(s)
}

// loadForms reads hebrew_forms.tsv and passes its words through n's fold, so
// a strategy that folds its tokens has a table in the same terms.
func loadForms(path string, n *Norm) *search.Forms {
	f, err := os.Open(path)
	check(err)
	defer f.Close()
	t, err := search.ReadForms(f)
	check(err)
	if n.Raw || (!n.Marks && n.Ktiv == "" && !n.AramaicAlef && !n.Divine) {
		return t // raw text matches no table anyway; v1 is the table as built
	}
	out := &search.Forms{Words: map[string]*search.FormEntry{}, Groups: map[string][]string{}}
	uniq := func(s []string) []string {
		slices.Sort(s)
		return slices.Compact(s)
	}
	for w, e := range t.Words {
		k := n.fold(w)
		ne := out.Words[k]
		if ne == nil {
			ne = &search.FormEntry{}
			out.Words[k] = ne
		}
		for _, p := range e.Prefix {
			if fp := n.fold(p); fp != k {
				ne.Prefix = append(ne.Prefix, fp)
			}
		}
		ne.Prefix = uniq(ne.Prefix)
		ne.Heads = uniq(append(ne.Heads, e.Heads...))
	}
	for h, g := range t.Groups {
		var ng []string
		for _, w := range g {
			ng = append(ng, n.fold(w))
		}
		out.Groups[h] = uniq(append(out.Groups[h], ng...))
	}
	return out
}
