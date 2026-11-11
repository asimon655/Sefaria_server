package search

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzQuery feeds a query through the whole pipeline: Parse, Expand, Expr and
// Match must never panic, and what Normalize makes must be what the index
// expects: words of letters and digits, single spaces between them.
//
//	go test ./internal/search -fuzz FuzzQuery -fuzztime 30s
func FuzzQuery(f *testing.F) {
	for _, s := range []string{
		`שבת`, `"אם אין אני לי"`, `creat*`, `רש"י`, `אל־הארץ`, `"`, `""`, `*`, `a*`, `"a b"*`, `" x`, `x "`, `<b>ב</b>ראשית`, `&amp;`, `&`, `<`,
		"a\x00b", "\xff", `"a" "b" c*`, `ה' אחד`,
	} {
		f.Add(s, "בראשית ברא אלהים את השמים ואת הארץ")
	}
	forms := &Forms{Words: map[string]*FormEntry{"שבת": {Prefix: []string{"בשבת", "השבת"}, Heads: []string{"שבת"}}}, Groups: map[string][]string{"שבת": {"שבת", "שבתות"}}}
	f.Fuzz(func(t *testing.T, q, segment string) {
		norm := Normalize(q)
		if !utf8.ValidString(norm) || strings.HasPrefix(norm, " ") || strings.HasSuffix(norm, " ") || strings.Contains(norm, "  ") {
			t.Fatalf("Normalize(%q) = %q", q, norm)
		}
		if again := Normalize(norm); again != norm {
			t.Fatalf("Normalize isn't stable on %q: %q then %q", q, norm, again)
		}
		terms := Parse(q)
		for _, all := range []bool{false, true} {
			clauses := Expand(terms, forms, Expansion{All: all})
			if len(clauses) != len(terms) {
				t.Fatalf("%q: %d terms, %d clauses", q, len(terms), len(clauses))
			}
			if len(clauses) == 0 {
				continue
			}
			if expr := Expr(clauses); strings.Count(expr, `"`)%2 != 0 {
				t.Fatalf("%q: unbalanced quotes in %s", q, expr)
			}
			toks := Tokens(segment)
			if h, ok := Match(toks, clauses); ok {
				if len(h.Clauses) != len(clauses) {
					t.Fatalf("%q: a hit with %d of %d clauses", q, len(h.Clauses), len(clauses))
				}
				Snippet(segment, clauses)
			}
		}
	})
}
