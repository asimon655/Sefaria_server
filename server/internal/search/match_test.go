package search

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMatchVectors runs testdata/match.tsv, the matcher's vectors shared with the app.
func TestMatchVectors(t *testing.T) {
	ff, err := os.Open("testdata/forms.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer ff.Close()
	forms, err := ReadForms(ff)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open("testdata/match.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Split(line, "\t")
		if len(c) != 4 {
			t.Fatalf("bad line %q", line)
		}
		q := Expand(Parse(c[0]), forms, ParseExpansion(c[1]))
		got := "-"
		if h, ok := Match(Tokens(c[2]), q); ok {
			got = h.Kind.String() + " " + positions(h)
		}
		if got != c[3] {
			t.Errorf("%s [%s] on %q = %q, want %q", c[0], c[1], c[2], got, c[3])
		}
		n++
	}
	if n < 15 {
		t.Fatalf("only %d vectors", n)
	}
}

// positions writes each clause's first occurrence, clauses separated by ";".
func positions(h Hit) string {
	var p []string
	for _, c := range h.Clauses {
		p = append(p, fmt.Sprint(c.Pos[0]))
	}
	return strings.Join(p, ";")
}
