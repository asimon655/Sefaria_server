// Package hebrew has small helpers for Hebrew numerals and text normalization.
package hebrew

import (
	"strings"
	"unicode"
)

var ones = []string{"", "א", "ב", "ג", "ד", "ה", "ו", "ז", "ח", "ט"}
var tens = []string{"", "י", "כ", "ל", "מ", "נ", "ס", "ע", "פ", "צ"}
var hundreds = []string{"", "ק", "ר", "ש", "ת"}

// Gematria formats n (1..9999) as Hebrew numerals without punctuation,
// using טו/טז for 15/16 and repeated ת for hundreds above 400.
func Gematria(n int) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	if n >= 1000 {
		b.WriteString(Gematria(n / 1000))
		b.WriteString("׳")
		n %= 1000
	}
	for n >= 400 {
		b.WriteString("ת")
		n -= 400
	}
	b.WriteString(hundreds[n/100])
	n %= 100
	switch n {
	case 15:
		b.WriteString("טו")
		return b.String()
	case 16:
		b.WriteString("טז")
		return b.String()
	}
	b.WriteString(tens[n/10])
	b.WriteString(ones[n%10])
	return b.String()
}

var letterValue = map[rune]int{
	'א': 1, 'ב': 2, 'ג': 3, 'ד': 4, 'ה': 5, 'ו': 6, 'ז': 7, 'ח': 8, 'ט': 9,
	'י': 10, 'כ': 20, 'ך': 20, 'ל': 30, 'מ': 40, 'ם': 40, 'נ': 50, 'ן': 50, 'ס': 60, 'ע': 70,
	'פ': 80, 'ף': 80, 'צ': 90, 'ץ': 90, 'ק': 100, 'ר': 200, 'ש': 300, 'ת': 400,
}

// ParseGematria parses Hebrew numerals, ignoring geresh/gershayim and quotes.
// It returns ok=false if s contains anything else.
func ParseGematria(s string) (int, bool) {
	total, seen := 0, false
	for _, r := range s {
		if v, ok := letterValue[r]; ok {
			total += v
			seen = true
			continue
		}
		switch r {
		case '׳', '״', '\'', '"', '’', '”':
			continue
		}
		return 0, false
	}
	return total, seen
}

// IsMark reports whether r is a Hebrew niqqud or cantillation mark.
func IsMark(r rune) bool {
	return r >= 0x0591 && r <= 0x05C7 && r != 0x05BE && r != 0x05C0 && r != 0x05C3 && r != 0x05C6
}

// StripMarks removes niqqud and cantillation marks.
func StripMarks(s string) string {
	return strings.Map(func(r rune) rune {
		if IsMark(r) {
			return -1
		}
		return r
	}, s)
}

// NormalizeTitle folds a title or ref for lookup: lowercase, "_" as space,
// unified quote marks, no Hebrew marks, collapsed whitespace.
func NormalizeTitle(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		switch {
		case r == '_' || unicode.IsSpace(r):
			space = true
			continue
		case IsMark(r):
			continue
		case r == '״' || r == '“' || r == '”':
			r = '"'
		case r == '׳' || r == '‘' || r == '’' || r == '`':
			r = '\''
		case r == '־':
			r = '-'
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
