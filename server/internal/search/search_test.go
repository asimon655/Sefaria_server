package search

import (
	"bufio"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sefaria/internal/catalog"
)

func TestNormalizeVectors(t *testing.T) {
	f, err := os.Open("testdata/normalize.tsv")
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
		in, want, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("no tab: %q", line)
		}
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
		n++
	}
	if n < 10 {
		t.Fatalf("only %d vectors", n)
	}
}

func TestParse(t *testing.T) {
	for q, want := range map[string]string{
		`בראשית ברא`:          `"בראשית" AND "ברא"`,
		`"בראשית ברא" אלהים`:  `"בראשית ברא" AND "אלהימ"`,
		`רש"י`:                `"רשי"`,
		`"אמר רש"י"`:          `"אמר רשי"`,
		`אל־הארץ`:             `"אל הארצ"`,
		`creat*`:              `"creat"*`,
		`a*`:                  `"a"`,
		`"in the begin*"`:     `"in the begin"*`,
		`  !! `:               ``,
		`"unclosed phrase`:    `"unclosed phrase"`,
		`God's "own words" x`: `"gods" AND "own words" AND "x"`,
	} {
		if got := Expr(Expand(Parse(q), nil, Expansion{})); got != want {
			t.Errorf("Parse(%q) = %s, want %s", q, got, want)
		}
	}
}

func TestSnippet(t *testing.T) {
	terms := Expand(Parse(`ברא creat*`), nil, Expansion{})
	if got, want := Snippet(`בְּרֵאשִׁ֖ית <big>בָּרָ֣א</big> אֱלֹהִ֑ים`, terms), `בְּרֵאשִׁ֖ית <b>בָּרָ֣א</b> אֱלֹהִ֑ים`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := Snippet(`God <i>created</i> &amp; &lt;x&gt;`, terms), `God <b>created</b> & ‹x›`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	long := strings.Repeat("a ", 100) + "created " + strings.Repeat("b ", 100)
	s := Snippet(long, terms)
	if !strings.HasPrefix(s, "… a") || !strings.HasSuffix(s, "b …") || !strings.Contains(s, "<b>created</b>") || len(strings.Fields(s)) != SnippetWords+2 {
		t.Errorf("long snippet: %q", s)
	}
}

func TestSearch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[int64]string{
		RowID(0, 0): "בְּרֵאשִׁית בָּרָא אֱלֹהִים",
		RowID(0, 5): "וַיִּבְרָא אֱלֹהִים",
		RowID(3, 1): "ברא אלהים את",
		RowID(3, 2): "אלהים ברא",
	}
	if _, err := db.Exec(Schema("he") + Schema("en") + "CREATE TABLE books(pos INTEGER PRIMARY KEY, title TEXT NOT NULL);"); err != nil {
		t.Fatal(err)
	}
	for id, s := range rows {
		if _, err := db.Exec("INSERT INTO he(rowid, t) VALUES(?, ?)", id, Normalize(s)); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	ix, err := Open(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for _, c := range []struct {
		q             string
		after, before int64
		want          []int64
	}{
		{`ברא אלהים`, -1, 1 << 62, []int64{RowID(0, 0), RowID(3, 1), RowID(3, 2)}},
		{`"ברא אלהים"`, -1, 1 << 62, []int64{RowID(0, 0), RowID(3, 1)}},
		{`ברא`, RowID(0, 0), 1 << 62, []int64{RowID(3, 1), RowID(3, 2)}},
		{`ברא`, -1, RowID(1, 0), []int64{RowID(0, 0)}},
		{`ויבר*`, -1, 1 << 62, []int64{RowID(0, 5)}},
		{`אלהימ`, -1, 1 << 62, []int64{RowID(0, 0), RowID(0, 5), RowID(3, 1), RowID(3, 2)}},
	} {
		got, err := ix.Search(context.Background(), "he", Expand(Parse(c.q), nil, Expansion{}), c.after, c.before, 10)
		if err != nil {
			t.Fatal(c.q, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.q, got, c.want)
		}
	}
	if b, s := SplitRowID(RowID(6503, 12345)); b != 6503 || s != 12345 {
		t.Errorf("SplitRowID: %d %d", b, s)
	}
}

func TestOrder(t *testing.T) {
	c := &catalog.Catalog{Books: []*catalog.Book{
		{Title: "Genesis"}, {Title: "Rashi on Genesis", Dependence: "Commentary"}, {Title: "Onkelos Genesis", Dependence: "Targum"},
		{Title: "Berakhot"}, {Title: "Rashi on Berakhot", Dependence: "Commentary"},
		{Title: "Covenant and Conversation", Categories: []string{"Tanakh", "Modern Commentary on Tanakh"}},
	}}
	if got := Order(c); !reflect.DeepEqual(got, []int{0, 3, 1, 2, 4, 5}) {
		t.Errorf("Order = %v", got)
	}
}
