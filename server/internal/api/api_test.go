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
)

// fixture builds a corpus with Genesis (3 chapters of 3, 2, 2 verses; he + en)
// and Pesach Haggadah (complex: Kadesh 2, Urchatz 1).
func fixture(t *testing.T) http.Handler {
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
	for _, b := range []*catalog.Book{gen, hag} {
		b.Slots = b.Root.Layout(0)
	}
	addVersion(gen, "he", true, func(i int) string { return fmt.Sprintf("he%d", i) })
	addVersion(gen, "en", true, func(i int) string { return fmt.Sprintf("en%d <b>x</b>", i) })
	addVersion(gen, "en", false, func(i int) string { return fmt.Sprintf("alt%d", i) })
	addVersion(hag, "he", true, func(i int) string { return fmt.Sprintf("hag%d", i) })
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	cat := &catalog.Catalog{BuildID: "test-build", Books: []*catalog.Book{gen, hag}}
	must(t, catalog.Save(filepath.Join(dir, "catalog.json"), cat))
	must(t, os.WriteFile(filepath.Join(dir, "toc.json"), []byte(`{"build_id":"test-build","tree":[]}`), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"build_id":"test-build"}`), 0o644))
	c, err := corpus.Open(dir)
	must(t, err)
	h, err := New(c)
	must(t, err)
	return h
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
