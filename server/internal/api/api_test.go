package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/links"
	"sefaria/internal/search"
)

// fixture builds a corpus with Genesis (3 chapters of 3, 2, 2 verses; he + en),
// Pesach Haggadah (complex: Kadesh 2, Urchatz 1) and Rashi on Genesis (chapter 1:
// verse 1 has 2 comments, verse 2 has 1), with links between them.
func fixture(t *testing.T) http.Handler {
	t.Helper()
	h, _ := fixtureCorpus(t)
	return h
}

func fixtureCorpus(t *testing.T) (http.Handler, *corpus.Corpus) {
	t.Helper()
	dir := t.TempDir()
	gen := &catalog.Book{Title: "Genesis", He: "בראשית", AltTitles: []string{"Gen"}, Categories: []string{"Tanakh", "Torah"},
		Root: &catalog.Node{Key: "Genesis", En: "Genesis", AddressTypes: []string{"Perek", "Pasuk"},
			Shape: &catalog.Shape{Sub: []*catalog.Shape{{N: 3}, {N: 2}, {N: 2}}}}}
	hag := &catalog.Book{Title: "Pesach Haggadah", He: "הגדה של פסח", Categories: []string{"Liturgy"},
		Root: &catalog.Node{Key: "Pesach Haggadah", En: "Pesach Haggadah", Children: []*catalog.Node{
			{Key: "Kadesh", En: "Kadesh", He: "קדש", AddressTypes: []string{"Integer"}, Shape: &catalog.Shape{N: 2}},
			{Key: "Urchatz", En: "Urchatz", He: "ורחץ", AddressTypes: []string{"Integer"}, Shape: &catalog.Shape{N: 1}},
		}}}
	rashi := &catalog.Book{Title: "Rashi on Genesis", He: "רש\"י על בראשית", Categories: []string{"Tanakh", "Rishonim on Tanakh"},
		Dependence: "Commentary", BaseTextTitles: []string{"Genesis"}, CollectiveTitle: "Rashi",
		Root: &catalog.Node{Key: "Rashi on Genesis", En: "Rashi on Genesis", AddressTypes: []string{"Perek", "Pasuk", "Comment"},
			Shape: &catalog.Shape{Sub: []*catalog.Shape{{Sub: []*catalog.Shape{{N: 2}, {N: 1}}}}}}}
	// Hebrew text for search forms (SERVER_SPEC §6.6a); the forms table is search/testdata/forms.tsv.
	exo := &catalog.Book{Title: "Leviticus", He: "ויקרא", Categories: []string{"Tanakh", "Torah"},
		Root: &catalog.Node{Key: "Leviticus", En: "Leviticus", AddressTypes: []string{"Perek", "Pasuk"},
			Shape: &catalog.Shape{Sub: []*catalog.Shape{{N: 4}}}}}
	exoText := []string{"זָכוֹר אֶת יוֹם הַשַּׁבָּת לְקַדְּשׁוֹ", "שַׁבָּת שַׁבָּתוֹן הוּא לָכֶם", "וַיֹּאמֶר מֹשֶׁה אֶל הָעָם", "וְאַיֵּה הַשֶּׂה לְעֹלָה"}
	w, err := corpus.NewWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := 0
	addVersion := func(b *catalog.Book, lang string, def bool, line func(i int) string) {
		v := &catalog.Version{ID: id, Lang: lang, Title: lang + " version", Default: def}
		id++
		lines := make([]string, b.Slots)
		for i := range lines {
			lines[i] = line(i)
		}
		w.Add(v, lines)
		b.Versions = append(b.Versions, v)
	}
	for _, b := range []*catalog.Book{gen, hag, rashi, exo} {
		b.Slots = b.Root.Layout(0)
	}
	addVersion(gen, "he", true, func(i int) string { return fmt.Sprintf("he%d", i) })
	addVersion(gen, "en", true, func(i int) string { return fmt.Sprintf("en%d <b>x</b>", i) })
	addVersion(gen, "en", false, func(i int) string { return fmt.Sprintf("alt%d", i) })
	addVersion(hag, "he", true, func(i int) string { return fmt.Sprintf("hag%d", i) })
	addVersion(rashi, "he", true, func(i int) string { return fmt.Sprintf("rashi%d", i) })
	addVersion(exo, "he", true, func(i int) string { return exoText[i] })
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	cat := &catalog.Catalog{BuildID: "test-build", Books: []*catalog.Book{gen, hag, rashi, exo}, LinkTypes: []string{"commentary", "quotation"}}
	// books: 0 Genesis, 1 Haggadah, 2 Rashi. Slots: Genesis 1:1=0, 1:2=1, 2:1=3; Rashi 1:1:1=0, 1:1:2=1, 1:2:1=2
	recs := links.Assemble([]links.Link{
		{ABook: 0, AStart: 0, AEnd: 1, BBook: 2, BStart: 0, BEnd: 1, Type: 0},                // Genesis 1:1 - Rashi 1:1:1
		{ABook: 0, AStart: 0, AEnd: 1, BBook: 2, BStart: 1, BEnd: 2, Type: 0},                // Genesis 1:1 - Rashi 1:1:2
		{ABook: 0, AStart: 0, AEnd: 1, BBook: 2, BStart: 1, BEnd: 2, Type: 1},                // duplicate with another type
		{ABook: 0, AStart: 1, AEnd: 2, BBook: 2, BStart: 2, BEnd: 3, Type: 0},                // Genesis 1:2 - Rashi 1:2:1
		{ABook: 1, AStart: 0, AEnd: 1, BBook: 0, BStart: 3, BEnd: 5, Type: 1, BCoarse: true}, // Kadesh 1 - Genesis 2 (whole chapter)
	}, cat.Books)
	must(t, links.Write(filepath.Join(dir, "links.bin"), recs))
	must(t, catalog.Save(filepath.Join(dir, "catalog.json"), cat))
	must(t, os.WriteFile(filepath.Join(dir, "toc.json"), []byte(`{"build_id":"test-build","tree":[]}`), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"build_id":"test-build"}`), 0o644))
	forms, err := os.ReadFile("../search/testdata/forms.tsv")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "hebrew_forms.tsv"), forms, 0o644))
	c, err := corpus.Open(dir)
	must(t, err)
	_, err = search.Write(c, filepath.Join(dir, "search.sqlite"), nil, nil)
	must(t, err)
	h, err := New(c)
	must(t, err)
	return h, c
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, h http.Handler, path string, out any) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: bad json %q: %v", path, rec.Body.String(), err)
		}
	}
	return rec
}

type textResp struct {
	Ref      string
	Versions map[string]struct{ ID int }
	Sections []struct {
		Ref    string
		First  int
		He, En []string
	}
	Prev, Next *string
	Error      *struct{ Code string }
}

func TestText(t *testing.T) {
	h := fixture(t)
	var r textResp

	get(t, h, "/v1/text/Genesis.1", &r)
	if r.Ref != "Genesis.1" || len(r.Sections) != 1 || !slices.Equal(r.Sections[0].He, []string{"he0", "he1", "he2"}) || r.Sections[0].En != nil {
		t.Fatalf("Genesis.1 = %+v", r)
	}
	if r.Prev != nil || r.Next == nil || *r.Next != "Genesis.2" {
		t.Errorf("prev/next = %v/%v", r.Prev, r.Next)
	}

	r = textResp{}
	get(t, h, "/v1/text/"+url.PathEscape("Gen 1:3-2:1")+"?lang=he,en", &r)
	if len(r.Sections) != 2 || r.Sections[0].Ref != "Genesis.1" || r.Sections[0].First != 3 ||
		!slices.Equal(r.Sections[1].En, []string{"en3 <b>x</b>"}) || *r.Prev != "Genesis.1" || *r.Next != "Genesis.2" {
		t.Fatalf("range = %+v", r)
	}

	r = textResp{}
	get(t, h, "/v1/text/Genesis.3?lang=en&en=2", &r)
	if r.Versions["en"].ID != 2 || !slices.Equal(r.Sections[0].En, []string{"alt5", "alt6"}) || r.Next != nil {
		t.Fatalf("version select = %+v", r)
	}

	r = textResp{}
	get(t, h, "/v1/text/Pesach_Haggadah", &r)
	if len(r.Sections) != 2 || r.Sections[0].Ref != "Pesach_Haggadah,_Kadesh" || r.Sections[1].Ref != "Pesach_Haggadah,_Urchatz" {
		t.Fatalf("complex = %+v", r)
	}
}

func TestErrors(t *testing.T) {
	h := fixture(t)
	for path, want := range map[string]struct {
		status int
		code   string
	}{
		"/v1/text/Exodus.1":          {404, "ref_not_found"},
		"/v1/text/Genesis.4":         {404, "ref_out_of_range"},
		"/v1/text/Genesis.x":         {400, "bad_ref"},
		"/v1/text/Genesis.1?lang=fr": {400, "bad_param"},
		"/v1/text/Genesis.1?he=9":    {404, "version_not_found"},
		"/v1/books/Nope":             {404, "book_not_found"},
		"/v1/nope":                   {404, "not_found"},
	} {
		var r textResp
		rec := get(t, h, path, &r)
		if rec.Code != want.status || r.Error == nil || r.Error.Code != want.code {
			t.Errorf("%s: %d %s, want %d %s", path, rec.Code, rec.Body.String(), want.status, want.code)
		}
	}
}

func TestBookResolveAndCaching(t *testing.T) {
	h := fixture(t)
	var b struct {
		Title    string
		Versions []map[string]any
	}
	get(t, h, "/v1/books/Gen", &b)
	if b.Title != "Genesis" || len(b.Versions) != 3 || b.Versions[0]["base"] != nil {
		t.Errorf("book = %+v", b)
	}

	var res map[string]string
	get(t, h, "/v1/resolve?q="+url.QueryEscape("בראשית ב:א"), &res)
	if res["ref"] != "Genesis.2.1" || res["kind"] != "segment" || res["human"] != "Genesis 2:1" {
		t.Errorf("resolve = %v", res)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/toc", nil)
	req.Header.Set("If-None-Match", `"test-build"`)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Errorf("etag: got %d", rec.Code)
	}
}

func TestLinks(t *testing.T) {
	h := fixture(t)
	type link struct {
		Anchor, Ref, Type string
		He                []string
	}
	type book struct {
		Title, Collective string
		Count             int
		Links             []link
	}
	type group struct {
		Category, He string
		Count        int
		Books        []book
	}
	var resp struct{ Groups []group }
	get(t, h, "/v1/links/Genesis.1.1?with_text=1", &resp)
	if len(resp.Groups) != 1 || resp.Groups[0].Category != "Commentary" || resp.Groups[0].He != "מפרשים" {
		t.Fatalf("groups = %+v", resp.Groups)
	}
	b := resp.Groups[0].Books[0]
	if b.Title != "Rashi on Genesis" || b.Collective != "Rashi" || b.Count != 2 || b.Links[0].Ref != "Rashi_on_Genesis.1.1.1" ||
		b.Links[1].Ref != "Rashi_on_Genesis.1.1.2" || b.Links[0].Anchor != "Genesis.1.1" || b.Links[0].Type != "commentary" {
		t.Errorf("book = %+v", b)
	}
	if !slices.Equal(b.Links[0].He, []string{"rashi0"}) {
		t.Errorf("with_text he = %v", b.Links[0].He)
	}

	// the other direction, a whole-chapter target, and grouping by category
	get(t, h, "/v1/links/Pesach_Haggadah,_Kadesh.1", &resp)
	if len(resp.Groups) != 1 || resp.Groups[0].Category != "Tanakh" || resp.Groups[0].Books[0].Links[0].Ref != "Genesis.2" {
		t.Errorf("haggadah links = %+v", resp.Groups)
	}
	// a section-level link shows on the section, not on its verses
	get(t, h, "/v1/links/Genesis.2", &resp)
	if len(resp.Groups) != 1 || resp.Groups[0].Books[0].Title != "Pesach Haggadah" {
		t.Errorf("Genesis 2 links = %+v", resp.Groups)
	}
	get(t, h, "/v1/links/Genesis.2.1", &resp)
	if len(resp.Groups) != 0 {
		t.Errorf("Genesis 2:1 links = %+v", resp.Groups)
	}
	get(t, h, "/v1/links/Rashi_on_Genesis.1.1.2", &resp)
	if len(resp.Groups) != 1 || resp.Groups[0].Books[0].Links[0].Ref != "Genesis.1.1" {
		t.Errorf("reverse links = %+v", resp.Groups)
	}

	// a range lists each target once; book= filters
	get(t, h, "/v1/links/Genesis.1?book=Pesach_Haggadah", &resp)
	if len(resp.Groups) != 0 {
		t.Errorf("filtered = %+v", resp.Groups)
	}
	get(t, h, "/v1/links/Genesis.1", &resp)
	if resp.Groups[0].Count != 3 {
		t.Errorf("chapter count = %d, want 3", resp.Groups[0].Count)
	}
}

// Link counts ride in the text response (there is no /v1/linkcounts).
func TestLinkCounts(t *testing.T) {
	h := fixture(t)
	if rec := get(t, h, "/v1/linkcounts/Genesis.1", nil); rec.Code != 404 {
		t.Errorf("/v1/linkcounts: %d, want 404", rec.Code)
	}
	var text struct {
		Sections []struct {
			LinkCounts []int `json:"link_counts"`
		}
	}
	get(t, h, "/v1/text/Genesis.1", &text)
	if !slices.Equal(text.Sections[0].LinkCounts, []int{2, 1, 0}) {
		t.Errorf("text link_counts = %v", text.Sections[0].LinkCounts)
	}
	get(t, h, "/v1/text/Genesis.2", &text)
	if !slices.Equal(text.Sections[0].LinkCounts, []int{0, 0}) { // the haggadah links the whole chapter, not each verse
		t.Errorf("Genesis 2 link_counts = %v", text.Sections[0].LinkCounts)
	}
}
