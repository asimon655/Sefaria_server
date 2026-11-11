package ref

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"strconv"
	"strings"
	"testing"

	"sefaria/internal/catalog"
)

func leaf(n int) *catalog.Shape { return &catalog.Shape{N: n} }
func sections(counts ...int) *catalog.Shape {
	s := &catalog.Shape{}
	for _, c := range counts {
		if c == 0 {
			s.Sub = append(s.Sub, nil)
		} else {
			s.Sub = append(s.Sub, leaf(c))
		}
	}
	return s
}

func jagged(key, en, he string, types []string, shape *catalog.Shape) *catalog.Node {
	return &catalog.Node{Key: key, En: en, He: he, AddressTypes: types, Shape: shape}
}

// fixtureCatalog has small books covering every ref shape the parser supports.
func fixtureCatalog() *catalog.Catalog {
	pp := []string{"Perek", "Pasuk"}
	books := []*catalog.Book{
		// An earlier book whose alternate title is another book's primary title.
		{Title: "Mishnah Berakhot", He: "משנה ברכות", AltTitles: []string{"Berakhot"},
			Root: jagged("Mishnah Berakhot", "Mishnah Berakhot", "", []string{"Perek", "Mishnah"}, sections(5))},
		{Title: "Genesis", He: "בראשית", AltTitles: []string{"Gen.", "Bereshit"},
			Root: jagged("Genesis", "Genesis", "", pp, sections(31, 25, 24))},
		{Title: "Berakhot", He: "ברכות",
			Root: jagged("Berakhot", "Berakhot", "", []string{"Talmud", "Integer"}, sections(0, 0, 10, 12, 6, 15, 7))}, // ends on amud a (4a)
		{Title: "Shulchan Arukh, Orach Chayim", He: "שולחן ערוך, אורח חיים", AltTitles: []string{"SA OC"},
			Root: jagged("Shulchan Arukh, Orach Chayim", "Shulchan Arukh, Orach Chayim", "", []string{"Siman", "Seif"}, sections(9, 6, 17))},
		{Title: "Pesach Haggadah", He: "הגדה של פסח", Root: &catalog.Node{Key: "Pesach Haggadah", En: "Pesach Haggadah", Children: []*catalog.Node{
			jagged("Kadesh", "Kadesh", "קדש", []string{"Integer"}, leaf(3)),
			{Key: "Magid", En: "Magid", He: "מגיד", Children: []*catalog.Node{
				jagged("Ha Lachma Anya", "Ha Lachma Anya", "הא לחמא עניא", []string{"Integer"}, leaf(2)),
				jagged("Four Questions", "Four Questions", "מה נשתנה", []string{"Integer"}, leaf(4)),
			}},
		}}},
		{Title: "Ohr LaYesharim on Jerusalem Talmud Yoma", He: "אור לישרים על תלמוד ירושלמי יומא", Root: &catalog.Node{
			Key: "Ohr LaYesharim on Jerusalem Talmud Yoma", En: "Ohr LaYesharim on Jerusalem Talmud Yoma", Children: []*catalog.Node{
				jagged("Introduction", "Introduction", "הקדמה", []string{"Integer"}, leaf(5)),
				{Key: "default", Default: true, AddressTypes: []string{"Integer", "Integer", "Integer"},
					Shape: &catalog.Shape{Sub: []*catalog.Shape{sections(3, 4), sections(2)}}},
			}}},
		// paragraphs numbered continuously across chapters (index_offsets_by_depth)
		{Title: "Zohar", He: "זהר", Root: &catalog.Node{Key: "Zohar", En: "Zohar", Children: []*catalog.Node{
			{Key: "Introduction", En: "Introduction", He: "הקדמה", AddressTypes: []string{"Integer", "Integer"},
				Shape: sections(3, 3, 4), Offsets: &catalog.Offsets{Sub: []int{0, 3, 6}}},
		}}},
		// a tractate that starts on amud b and ends on amud a
		{Title: "Tamid", He: "תמיד",
			Root: jagged("Tamid", "Tamid", "", []string{"Talmud", "Integer"}, sections(0, 3, 4))},
	}
	for _, b := range books {
		b.Slots = b.Root.Layout(0)
	}
	c := &catalog.Catalog{Books: books}
	c.Link()
	return c
}

func TestVectors(t *testing.T) {
	c := fixtureCatalog()
	f, err := os.Open("testdata/vectors.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		col := strings.Split(line, "\t")
		in, url, human, he := col[0], col[1], col[2], col[3]
		start, _ := strconv.Atoi(col[4])
		end, _ := strconv.Atoi(col[5])
		t.Run(in, func(t *testing.T) {
			r, err := Parse(c, in)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := r.URL(); got != url {
				t.Errorf("URL = %q, want %q", got, url)
			}
			if got := r.Human(); got != human {
				t.Errorf("Human = %q, want %q", got, human)
			}
			if got := r.Hebrew(); got != he {
				t.Errorf("Hebrew = %q, want %q", got, he)
			}
			s, e, err := r.Slots()
			if err != nil || s != start || e != end {
				t.Errorf("Slots = %d,%d,%v want %d,%d", s, e, err, start, end)
			}
			// every output form must parse back to the same ref
			for _, form := range []string{r.URL(), r.Human(), r.Hebrew()} {
				r2, err := Parse(c, form)
				if err != nil || r2.URL() != url {
					t.Errorf("round trip %q: got %q, %v", form, r2.URL(), err)
				}
			}
		})
	}
}

func TestErrors(t *testing.T) {
	c := fixtureCatalog()
	cases := []struct {
		in       string
		parseErr error
		rangeErr error
	}{
		{"Genesiss 1:1", ErrUnknownTitle, nil},
		{"Genesis " + strings.Repeat("1.", MaxLen), ErrTooLong, nil},
		{"Genesis 1:1:1", ErrBadSection, nil},
		{"Genesis x", ErrBadSection, nil},
		{"Genesis 4:1", nil, catalog.ErrOutOfRange},
		{"Genesis 1:40", nil, catalog.ErrOutOfRange},
		{"Berakhot 1a", nil, catalog.ErrOutOfRange},             // empty daf
		{"Berakhot 1", nil, catalog.ErrOutOfRange},              // a daf with neither amud
		{"Berakhot 4b", nil, catalog.ErrOutOfRange},             // the last daf has only amud a
		{"Berakhot 9", nil, catalog.ErrOutOfRange},              // past the end
		{"Genesis -5", ErrBadSection, nil},                      // a range end without a start
		{"Genesis 1:2-3:4:5", ErrBadSection, nil},               // a range end longer than its start
		{"Zohar, Introduction 2:1", nil, catalog.ErrOutOfRange}, // chapter 2 starts at paragraph 4
	}
	for _, tc := range cases {
		r, err := Parse(c, tc.in)
		if tc.parseErr != nil {
			if !errors.Is(err, tc.parseErr) {
				t.Errorf("%q: parse err = %v, want %v", tc.in, err, tc.parseErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if _, _, err := r.Slots(); !errors.Is(err, tc.rangeErr) {
			t.Errorf("%q: slots err = %v, want %v", tc.in, err, tc.rangeErr)
		}
	}
}

func TestAtAndSection(t *testing.T) {
	c := fixtureCatalog()
	for _, tc := range []struct {
		book    string
		slot    int
		seg     string
		section string
	}{
		{"Genesis", 0, "Genesis.1.1", "Genesis.1"},
		{"Genesis", 31, "Genesis.2.1", "Genesis.2"},
		{"Berakhot", 10, "Berakhot.2b.1", "Berakhot.2b"},
		{"Pesach Haggadah", 4, "Pesach_Haggadah,_Magid,_Ha_Lachma_Anya.2", "Pesach_Haggadah,_Magid,_Ha_Lachma_Anya"},
		{"Ohr LaYesharim on Jerusalem Talmud Yoma", 10, "Ohr_LaYesharim_on_Jerusalem_Talmud_Yoma.1.2.3", "Ohr_LaYesharim_on_Jerusalem_Talmud_Yoma.1.2"},
		{"Zohar", 4, "Zohar,_Introduction.2.5", "Zohar,_Introduction.2"},
	} {
		r := At(c.BookByTitle(tc.book), tc.slot)
		if r.URL() != tc.seg || r.Section().URL() != tc.section {
			t.Errorf("At(%s, %d) = %s / %s, want %s / %s", tc.book, tc.slot, r.URL(), r.Section().URL(), tc.seg, tc.section)
		}
	}
}

var update = flag.Bool("update", false, "rewrite testdata/fixture_catalog.json")

// TestFixtureJSON keeps testdata/fixture_catalog.json (the fixture catalog in
// the /v1/books JSON shape) in sync, so the Kotlin app tests use the same books.
func TestFixtureJSON(t *testing.T) {
	got, err := json.MarshalIndent(fixtureCatalog().Books, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const path = "testdata/fixture_catalog.json"
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s is stale; run go test ./internal/ref -run TestFixtureJSON -update", path)
	}
}

func TestFromSlots(t *testing.T) {
	c := fixtureCatalog()
	for _, tc := range []struct {
		book       string
		start, end int
		want       string
	}{
		{"Genesis", 0, 1, "Genesis.1.1"},
		{"Genesis", 0, 5, "Genesis.1.1-5"},
		{"Genesis", 31, 56, "Genesis.2"},        // exactly a section
		{"Genesis", 29, 34, "Genesis.1.30-2.3"}, // across sections
		{"Pesach Haggadah", 0, 3, "Pesach_Haggadah,_Kadesh"},
		{"Pesach Haggadah", 2, 5, "Pesach_Haggadah,_Kadesh.3"}, // crosses nodes: cut at the node end
	} {
		if got := FromSlots(c.BookByTitle(tc.book), tc.start, tc.end).URL(); got != tc.want {
			t.Errorf("FromSlots(%s, %d, %d) = %s, want %s", tc.book, tc.start, tc.end, got, tc.want)
		}
	}
}
