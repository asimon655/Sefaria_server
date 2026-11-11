package ref

import (
	"testing"
)

// FuzzParse feeds Parse anything: it must answer with a ref or an error, never
// panic, and a ref it accepts must resolve, format and parse back to itself.
// The seeds are the shared vectors and the odd inputs that once got through.
//
//	go test ./internal/ref -fuzz FuzzParse -fuzztime 30s
func FuzzParse(f *testing.F) {
	for _, s := range []string{
		"Genesis 1:1", "Genesis.1.1-5", "gen 1:30-2:3", "בראשית ג:טו", "Berakhot 2a:5-3b:2", "Berakhot 3", "Berakhot 4", "Tamid 1",
		"Shulchan Arukh, Orach Chayim 2:3", "Pesach Haggadah, Magid, Four Questions 1-2", "Zohar, Introduction 2:4-6",
		"Genesis -", "Genesis 1-", "Genesis -5", "Genesis 1:", "Genesis :", "Berakhot a", "Berakhot 2a-", "Berakhot b-a",
		"Genesis 1:1-1:1:1", "Genesis 99999999999999999999", "Zohar 1:1-", "Tamid -1b", "ברכות ב ע\"א-", ",", "-", "",
	} {
		f.Add(s)
	}
	c := fixtureCatalog()
	f.Fuzz(func(t *testing.T, in string) {
		r, err := Parse(c, in)
		if err != nil {
			return
		}
		url, human, he := r.URL(), r.Human(), r.Hebrew()
		start, end, err := r.Slots()
		if err != nil {
			return // well formed, out of range
		}
		if start < 0 || start >= end || end > r.Book.Slots {
			t.Fatalf("%q: slots [%d, %d) of %d", in, start, end, r.Book.Slots)
		}
		for _, form := range []string{url, human, he} {
			r2, err := Parse(c, form)
			if err != nil {
				t.Fatalf("%q: its form %q doesn't parse: %v", in, form, err)
			}
			if s2, e2, err := r2.Slots(); err != nil || s2 != start || e2 != end {
				t.Fatalf("%q: its form %q is slots [%d, %d) (%v), not [%d, %d)", in, form, s2, e2, err, start, end)
			}
		}
	})
}
