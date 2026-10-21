// Package search builds and queries the full-text index (docs/SERVER_SPEC.md §6.6).
//
// Text is normalised before it reaches SQLite, and queries are normalised the
// same way, so FTS5 only ever sees space-separated lowercase tokens of letters
// and digits. The app ports Normalize to Kotlin and checks it against the same
// vectors (testdata/normalize.tsv), so its offline index matches the server's.
package search

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"sefaria/internal/hebrew"
)

// NormalizeVersion names the normaliser's rules. Book index files record it;
// change it whenever Normalize's output changes, so they are rebuilt.
const NormalizeVersion = 1

// finals maps Hebrew final letters to their regular forms.
var finals = map[rune]rune{'ך': 'כ', 'ם': 'מ', 'ן': 'נ', 'ף': 'פ', 'ץ': 'צ'}

// Normalize turns text (which may hold HTML) into search tokens: tags and
// entities removed, niqqud and cantillation removed, final letters unified,
// quote marks inside words dropped (רש"י → רשי), Latin lowercased, and every
// other character a separator. Tokens are joined by single spaces.
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	sep := false
	emit := func(r rune) {
		if sep && b.Len() > 0 {
			b.WriteByte(' ')
		}
		sep = false
		b.WriteRune(r)
	}
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '<':
			if j := strings.IndexByte(s[i:], '>'); j >= 0 {
				sep = sep || !inline(s[i+1:i+j])
				i += j + 1
				continue
			}
		case r == '&':
			if j := strings.IndexByte(s[i:], ';'); j > 0 && j < 10 {
				i += j + 1
				sep = true
				continue
			}
		}
		i += n
		// Fast paths for ASCII and Hebrew letters, which are most of the text;
		// they give what the general case below would.
		switch {
		case r < 0x80:
			switch {
			case 'a' <= r && r <= 'z', '0' <= r && r <= '9':
				emit(r)
			case 'A' <= r && r <= 'Z':
				emit(r + 'a' - 'A')
			case r == '"' || r == '\'' || r == '`':
			default:
				sep = true
			}
			continue
		case r >= 0x05D0 && r <= 0x05EA:
			switch r {
			case 'ך', 'ם', 'ן', 'ף', 'ץ':
				r++ // the regular form follows the final one
			}
			emit(r)
			continue
		case hebrew.IsMark(r):
			continue
		}
		switch {
		case hebrew.IsMark(r), unicode.Is(unicode.Mn, r), isQuote(r):
			// dropped without separating: inside a word they are part of it
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if f, ok := finals[r]; ok {
				r = f
			}
			emit(unicode.ToLower(r))
		default:
			sep = true
		}
	}
	return b.String()
}

// inline reports whether a tag (the text between < and >) can sit inside a
// word, as in <big>ב</big>ראשית; other tags (br, sup, footnotes) separate words.
func inline(tag string) bool {
	tag = strings.TrimPrefix(tag, "/")
	if i := strings.IndexAny(tag, " /"); i >= 0 {
		tag = tag[:i]
	}
	switch strings.ToLower(tag) {
	case "b", "big", "small", "span", "u", "strong", "em":
		return true
	}
	return false
}

func isQuote(r rune) bool {
	switch r {
	case '"', '\'', '׳', '״', '‘', '’', '“', '”', '`':
		return true
	}
	return false
}
