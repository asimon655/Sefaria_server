package api

import (
	"bufio"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sefaria/internal/corpus"
	"sefaria/internal/search"
)

// TestQueries runs the search test set (search/testdata/queries.tsv) against a
// full build: SEFARIA_CORPUS=<corpus root> go test ./internal/api -run TestQueries.
// A must-hit ref must be among the first 20 ranked hits; a must-not ref's text
// must not match the query at all.
func TestQueries(t *testing.T) {
	root := os.Getenv("SEFARIA_CORPUS")
	if root == "" {
		t.Skip("SEFARIA_CORPUS not set")
	}
	c, err := corpus.OpenCurrent(root)
	must(t, err)
	h, err := New(c, WithRateLimit(0, 0))
	must(t, err)
	var forms *search.Forms
	if f, err := os.Open(filepath.Join(c.Dir, "hebrew_forms.tsv")); err == nil {
		forms, err = search.ReadForms(f)
		f.Close()
		must(t, err)
	}
	f, err := os.Open("../search/testdata/queries.tsv")
	must(t, err)
	defer f.Close()
	sc := bufio.NewScanner(f)
	pass, fail, gaps, closed := 0, 0, 0, 0
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		gap := strings.HasPrefix(line, "!")
		line = strings.TrimPrefix(line, "!")
		errorf := t.Errorf
		if gap {
			errorf = t.Logf
		}
		col := strings.Split(line, "\t")
		if len(col) != 4 {
			t.Fatalf("queries.tsv:%d: %d columns", n, len(col))
		}
		params := url.Values{}
		if col[1] != "-" {
			params, err = url.ParseQuery(col[1])
			must(t, err)
		}
		params.Set("q", col[0])
		params.Set("limit", "20")
		var r searchResp
		if rec := get(t, h, "/v1/search?"+params.Encode(), &r); rec.Code != 200 {
			errorf("queries.tsv:%d %s: %d %s", n, col[0], rec.Code, rec.Body)
			if !gap {
				fail++
			}
			continue
		}
		ok := true
		for _, want := range fields(col[2]) {
			found := false
			for _, got := range r.refs() {
				found = found || got == want || strings.HasPrefix(got, want+".")
			}
			if !found {
				errorf("queries.tsv:%d %s [%s]: %s not in the first 20: %v", n, col[0], col[1], want, r.refs())
				ok = false
			}
		}
		// A must-not ref: its text, expanded as the query was, doesn't match.
		x := search.Expansion{Off: params.Get("expand") == "0", All: params.Get("forms") == "all", Drop: map[string]bool{}}
		for _, d := range params["drop"] {
			x.Drop[search.Normalize(d)] = true
		}
		q := search.Expand(search.Parse(col[0]), forms, x)
		lang := cmpLang(params.Get("lang"), col[0])
		for _, not := range fields(col[3]) {
			var tr textResp
			if rec := get(t, h, "/v1/text/"+url.PathEscape(not)+"?lang="+lang, &tr); rec.Code != 200 || len(tr.Sections) == 0 {
				errorf("queries.tsv:%d: must-not ref %s: %d", n, not, rec.Code)
				ok = false
				continue
			}
			segs := tr.Sections[0].He
			if lang == "en" {
				segs = tr.Sections[0].En
			}
			for _, s := range segs {
				if _, m := search.Match(search.Tokens(s), q); m {
					errorf("queries.tsv:%d %s [%s]: %s matches: %s", n, col[0], col[1], not, s)
					ok = false
				}
			}
		}
		switch {
		case gap && ok:
			closed++
			t.Logf("queries.tsv:%d %s: known gap now passes; drop its \"!\"", n, col[0])
		case gap:
			gaps++
		case ok:
			pass++
		default:
			fail++
		}
	}
	t.Logf("queries.tsv: %d passed, %d failed, %d known gaps (%d of them now pass)", pass, fail, gaps+closed, closed)
}

func fields(s string) []string {
	if s == "-" {
		return nil
	}
	return strings.Fields(s)
}

func cmpLang(lang, q string) string {
	if lang != "" {
		return lang
	}
	if search.IsHebrew(q) {
		return "he"
	}
	return "en"
}
