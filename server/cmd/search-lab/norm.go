package main

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"sefaria/internal/hebrew"
	"sefaria/internal/search"
)

// A Norm turns a segment (HTML) or a query word into tokens. Every strategy
// applies the same Norm to the text it indexes and to the queries it reads,
// so "normalise before indexing" and "normalise the query" are the same
// function; the raw Norm shows what happens when neither does.
type Norm struct {
	Name string
	// Raw keeps niqqud, cantillation and final letters (only splits on
	// punctuation and spaces). Quote marks inside a word stay too.
	Raw bool
	// Marks keeps gershayim/geresh inside Hebrew words as ״/׳ (ר"ע stays
	// ר״ע, distinct from רע; ה' is ה׳), instead of dropping them.
	Marks bool
	// Divine folds the spellings of the Tetragrammaton (יהוה, ה׳, יקוק, ידוד,
	// יי, ייי, ה, השם is NOT folded: it is also "the name") to one token, יהוה.
	// Needs Marks for ה׳ (with plain normalising ה' is the letter ה).
	Divine bool
	// Ktiv: "" none, "mild" (וו→ו, יי→י), "full" (drop every ו and י after a
	// word's first letter): full and defective spellings become one token.
	Ktiv string
	// AramaicAlef folds a word-final א to ה (מלכא ≡ מלכה, אורייתא ≡ אורייתה).
	AramaicAlef bool
}

// Tokens is Norm's version of search.Tokens.
func (n *Norm) Tokens(seg string) []string {
	if !n.Raw && !n.Marks && n.Ktiv == "" && !n.AramaicAlef && !n.Divine {
		return search.Tokens(seg) // the production normaliser, exactly
	}
	var toks []string
	if n.Raw {
		toks = rawTokens(seg)
	} else if n.Marks {
		toks = markTokens(seg)
	} else {
		toks = search.Tokens(seg)
	}
	out := toks[:0]
	for _, t := range toks {
		if t = n.fold(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// Fold applies the token-level folds to one normalised token (used for the
// forms table and vocabularies, which hold normalised words).
func (n *Norm) fold(t string) string {
	if n.Divine {
		// the name alone, or after a prefix chain (וה׳, לה׳, ויי, ליהוה)
		for _, name := range []string{"יהוה", "ה׳", "יקוק", "ידוד", "ייי", "יי", "יקוה"} {
			if rest, ok := strings.CutSuffix(t, name); ok && (rest == "" || search.PrefixChains[rest]) {
				return rest + "יהוה"
			}
		}
	}
	if !search.IsHebrew(t) {
		return t
	}
	if n.AramaicAlef && utf8.RuneCountInString(t) >= 3 && strings.HasSuffix(t, "א") {
		t = strings.TrimSuffix(t, "א") + "ה"
	}
	switch n.Ktiv {
	case "mild":
		t = strings.ReplaceAll(strings.ReplaceAll(t, "וו", "ו"), "יי", "י")
	case "full":
		rs := []rune(t)
		if len(rs) > 2 {
			b := []rune{rs[0]}
			for _, r := range rs[1:] {
				if r != 'ו' && r != 'י' {
					b = append(b, r)
				}
			}
			if len(b) >= 2 {
				t = string(b)
			}
		}
	}
	return t
}

// rawTokens splits on everything that is not a letter, a digit or a mark:
// niqqud, cantillation, final letters and quote marks stay as typed. Tags
// and entities are still removed (they aren't text).
func rawTokens(seg string) []string {
	seg = stripTags(seg)
	return strings.FieldsFunc(seg, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || hebrew.IsMark(r) || unicode.Is(unicode.Mn, r) || r == '"' || r == '\'' || r == '׳' || r == '״')
	})
}

// markTokens is search.Tokens, except that a quote mark between two Hebrew
// letters is kept as ״ and one after a word's last Hebrew letter as ׳ (ה',
// א'), so abbreviations and numerals are tokens of their own.
func markTokens(seg string) []string {
	seg = stripTags(seg)
	// Mark the quotes we keep with private-use runes the normaliser treats as
	// letters, normalise, then turn them back.
	rs := []rune(seg)
	heb := func(i int) bool {
		for i >= 0 && i < len(rs) && (hebrew.IsMark(rs[i]) || unicode.Is(unicode.Mn, rs[i])) {
			i-- // look through niqqud before the quote
		}
		return i >= 0 && i < len(rs) && rs[i] >= 0x05D0 && rs[i] <= 0x05EA
	}
	hebAfter := func(i int) bool { return i < len(rs) && rs[i] >= 0x05D0 && rs[i] <= 0x05EA }
	var b strings.Builder
	for i, r := range rs {
		switch r {
		case '"', '״', '”', '“':
			if heb(i-1) && hebAfter(i+1) {
				b.WriteRune(0xE001)
				continue
			}
		case '\'', '׳', '’', '‘':
			if heb(i-1) && !hebAfter(i+1) {
				b.WriteRune(0xE002)
				continue
			}
			if heb(i-1) && hebAfter(i+1) { // ר'ע is rare; treat as gershayim
				b.WriteRune(0xE001)
				continue
			}
		}
		b.WriteRune(r)
	}
	toks := strings.Fields(normalizePUA(b.String()))
	for i, t := range toks {
		t = strings.ReplaceAll(t, "", "״")
		t = strings.ReplaceAll(t, "", "׳")
		toks[i] = search.Fold(t)
	}
	return toks
}

// normalizePUA is search.Normalize with the two private-use marks kept as
// letters. search.Normalize treats U+E001/U+E002 as separators (they are not
// letters), so they are swapped for ASCII placeholders it keeps and back.
func normalizePUA(s string) string {
	// '\x01' and '\x02' would be separators too; use rare Latin letters that
	// the texts never hold next to Hebrew and lowercase stays the same.
	s = strings.ReplaceAll(s, "", "ǂ")
	s = strings.ReplaceAll(s, "", "ǁ")
	s = search.Normalize(s)
	s = strings.ReplaceAll(s, "ǂ", "")
	return strings.ReplaceAll(s, "ǁ", "")
}

func stripTags(s string) string {
	if !strings.ContainsAny(s, "<&") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		switch s[i] {
		case '<':
			if j := strings.IndexByte(s[i:], '>'); j >= 0 {
				tag := strings.ToLower(strings.TrimPrefix(s[i+1:i+j], "/"))
				if k := strings.IndexAny(tag, " /"); k >= 0 {
					tag = tag[:k]
				}
				switch tag {
				case "b", "big", "small", "span", "u", "strong", "em":
				default:
					b.WriteByte(' ')
				}
				i += j + 1
				continue
			}
		case '&':
			if j := strings.IndexByte(s[i:], ';'); j > 0 && j < 10 {
				b.WriteByte(' ')
				i += j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// Parse reads a query as search.Parse does, with n's tokens.
func (n *Norm) Parse(q string) []search.Term {
	var terms []search.Term
	add := func(s string) {
		toks := n.Tokens(s)
		if len(toks) == 0 {
			return
		}
		prefix := strings.HasSuffix(strings.TrimSpace(s), "*") && utf8.RuneCountInString(toks[len(toks)-1]) >= 3
		terms = append(terms, search.Term{Tokens: toks, Prefix: prefix})
	}
	rs := []rune(q)
	space := func(i int) bool { return i < 0 || i >= len(rs) || unicode.IsSpace(rs[i]) }
	start, inPhrase := 0, false
	for i := 0; i <= len(rs); i++ {
		switch {
		case i == len(rs):
			add(string(rs[start:i]))
		case rs[i] == '"' && !inPhrase && space(i-1):
			start, inPhrase = i+1, true
		case rs[i] == '"' && inPhrase && space(i+1):
			add(string(rs[start:i]))
			start, inPhrase = i+1, false
		case space(i) && !inPhrase:
			add(string(rs[start:i]))
			start = i + 1
		}
	}
	return terms
}
