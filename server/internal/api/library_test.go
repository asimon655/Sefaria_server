package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sefaria/internal/bookfile"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
)

var testDict = []byte(strings.Repeat("he0 en0 <b>x</b> rashi hag ", 40))

func writeBook(t *testing.T, h http.Handler, c *corpus.Corpus, b *catalog.Book, block int) []byte {
	t.Helper()
	var buf bytes.Buffer
	lines := func(v *catalog.Version) []byte { return c.Lines(v, 0, b.Slots) }
	must(t, bookfile.Write(&buf, b, get(t, h, "/v1/books/"+url.PathEscape(b.Title), nil).Body.Bytes(), lines, testDict, block))
	return buf.Bytes()
}

// A book file holds the /v1/books response and the default versions' segments,
// read back exactly, whatever the block size.
func TestBookFile(t *testing.T) {
	h, c := fixtureCorpus(t)
	for _, b := range c.Catalog.Books {
		for _, block := range []int{1, 8, 20, bookfile.Block} {
			p := writeBook(t, h, c, b, block)
			if again := writeBook(t, h, c, b, block); !bytes.Equal(p, again) {
				t.Fatalf("%s: writing twice gives different bytes", b.Title)
			}
			f, err := bookfile.Open(p, testDict)
			must(t, err)
			m, err := f.Meta()
			must(t, err)
			if want := get(t, h, "/v1/books/"+url.PathEscape(b.Title), nil).Body.Bytes(); !bytes.Equal(m, want) {
				t.Errorf("%s meta = %s", b.Title, m)
			}
			if bytes.Contains(m, []byte("links_")) {
				t.Errorf("%s meta has build-specific link fields: %s", b.Title, m)
			}
			for _, lang := range []string{"he", "en"} {
				v := b.DefaultVersion(lang)
				for start := 0; start <= b.Slots; start++ {
					for end := start; end <= b.Slots; end++ {
						got, err := f.Segments(lang, start, end)
						must(t, err)
						var want []string
						if v != nil && end > start {
							want = c.Segments(v, start, end)
						}
						if strings.Join(got, "|") != strings.Join(want, "|") || len(got) != len(want) {
							t.Fatalf("%s %s [%d,%d) block %d = %q, want %q", b.Title, lang, start, end, block, got, want)
						}
					}
				}
			}
		}
	}
	p := writeBook(t, h, c, c.Catalog.Books[0], 8)
	if _, err := bookfile.Open(p, []byte("another dictionary")); err == nil {
		t.Error("opened with the wrong dictionary")
	}
}

// The library as sefaria-library writes it: book files, links file, manifest.
// With SFB_FIXTURE_DIR set it also writes the app's test fixture there
// (app/src/test/resources/library): the library plus the server's responses the
// app must reproduce offline (LibraryTest.kt).
func TestLibrary(t *testing.T) {
	h, c := fixtureCorpus(t)
	dir := filepath.Join(c.Dir, "library")
	meta := func(b *catalog.Book) ([]byte, error) {
		return get(t, h, "/v1/books/"+url.PathEscape(b.Title), nil).Body.Bytes(), nil
	}
	m, err := bookfile.BuildLibrary(c, dir, testDict, 8, 2, meta)
	must(t, err)
	if m.Links == nil || len(m.Books) != len(c.Catalog.Books) || m.Dict.Bytes != int64(len(testDict)) {
		t.Fatalf("manifest = %+v", m)
	}
	// Index files, and the forms table.
	for i, e := range m.Books {
		ib, err := os.ReadFile(filepath.Join(dir, e.Index))
		must(t, err)
		ix, err := bookfile.OpenIndex(ib)
		must(t, err)
		if ix.Header.SFB != e.File || int64(len(ib)) != e.IndexBytes {
			t.Errorf("%s: index header %+v", c.Catalog.Books[i].Title, ix.Header)
		}
		if c.Catalog.Books[i].Title == "Leviticus" {
			if got := ix.Blocks("he", "שבת"); len(got) != 1 {
				t.Errorf("Leviticus: שבת in blocks %v", got)
			}
		}
	}
	if m.Forms == nil {
		t.Error("no forms table in the manifest")
	}
	// The word filters: one per book, of its book file, served like the other files.
	if m.Filters == nil {
		t.Fatal("no word filters in the manifest")
	}
	fb := get(t, h, "/v1/library/"+m.Filters.File, nil).Body.Bytes()
	fs, err := bookfile.OpenFilters(fb)
	must(t, err)
	if len(fs.Books) != len(m.Books) || fs.Group != 0 || int64(len(fb)) != m.Filters.Bytes {
		t.Fatalf("filters: %d books, group %d, %d bytes", len(fs.Books), fs.Group, len(fb))
	}
	for i, e := range m.Books {
		if fs.SFB[i] != e.File {
			t.Errorf("%s: filter of %s", e.Book, fs.SFB[i])
		}
		if e.Book == "Leviticus" && !fs.Books[i].Contains(bookfile.Hash("שבת")) {
			t.Error("Leviticus: שבת not in its filter")
		}
	}
	again, err := bookfile.BuildLibrary(c, dir, testDict, 8, 2, meta)
	must(t, err)
	if again.Links.SHA256() != m.Links.SHA256() || again.Books[0].SHA256() != m.Books[0].SHA256() || again.Books[0].Index != m.Books[0].Index {
		t.Error("building twice gives different files")
	}
	lb, err := os.ReadFile(filepath.Join(dir, m.Links.File))
	must(t, err)
	l, err := bookfile.OpenLinks(lb)
	must(t, err)
	if len(l.Books) != len(c.Catalog.Books) || l.Books[0].File != m.Books[0].File || len(l.LinkTypes) != 2 {
		t.Fatalf("links header = %+v", l.LinksHeader)
	}
	for i, b := range c.Catalog.Books {
		recs, err := l.Records(i)
		must(t, err)
		if len(recs) != b.LinksN {
			t.Fatalf("%s: %d records, want %d", b.Title, len(recs), b.LinksN)
		}
		for j, r := range recs {
			if want := c.Links.At(b.LinksOff + j); r != want {
				t.Errorf("%s record %d = %+v, want %+v", b.Title, j, r, want)
			}
		}
		mj, err := l.Meta(i)
		must(t, err)
		var bm bookfile.BookMeta
		must(t, json.Unmarshal(mj, &bm))
		if bm.Title != b.Title || bm.Slots != b.Slots || bm.Root == nil {
			t.Errorf("meta %d = %s", i, mj)
		}
	}

	out := os.Getenv("SFB_FIXTURE_DIR")
	if out == "" {
		return
	}
	must(t, os.RemoveAll(out))
	must(t, os.MkdirAll(filepath.Join(out, "server"), 0o755))
	names, err := os.ReadDir(dir)
	must(t, err)
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n.Name()))
		must(t, err)
		must(t, os.WriteFile(filepath.Join(out, n.Name()), b, 0o644))
	}
	// Responses the app must reproduce from the library, by file name.
	for name, path := range map[string]string{
		"text-genesis-1":    "/v1/text/Genesis.1?lang=he,en",
		"text-genesis-2":    "/v1/text/Genesis.2?lang=he,en",
		"text-kadesh":       "/v1/text/Pesach_Haggadah,_Kadesh?lang=he,en",
		"text-rashi-1-1":    "/v1/text/Rashi_on_Genesis.1.1?lang=he,en",
		"links-genesis-1-1": "/v1/links/Genesis.1.1",
		"links-genesis-1-2": "/v1/links/Genesis.1.2",
		"links-genesis-2-1": "/v1/links/Genesis.2.1",
		"links-rashi-1-1-2": "/v1/links/Rashi_on_Genesis.1.1.2",
		"links-kadesh-1":    "/v1/links/Pesach_Haggadah,_Kadesh.1",
		"links-genesis-3-1": "/v1/links/Genesis.3.1",
		"withtext-rashi":    "/v1/links/Genesis.1.1?with_text=1&lang=he,en&book=Rashi_on_Genesis",
		"withtext-haggadah": "/v1/links/Genesis.2?with_text=1&lang=he,en&book=Pesach_Haggadah",
		"links-genesis-2":   "/v1/links/Genesis.2",
		// Search in library order, which the phone reproduces offline (SERVER_SPEC §6.6).
		"search-he":          "/v1/search?q=he1&lang=he&order=library",
		"search-prefix":      "/v1/search?q=rash*&lang=he&order=library",
		"search-phrase-en":   "/v1/search?q=%22en0+x%22&lang=en&order=library",
		"search-forms":       "/v1/search?q=" + url.QueryEscape("שבת") + "&order=library",
		"search-forms-sheh":  "/v1/search?q=" + url.QueryEscape("שה") + "&order=library",
		"search-forms-all":   "/v1/search?q=" + url.QueryEscape("אמר") + "&forms=all&order=library",
		"search-forms-drop":  "/v1/search?q=" + url.QueryEscape("שבת") + "&drop=" + url.QueryEscape("השבת") + "&order=library",
		"search-forms-off":   "/v1/search?q=" + url.QueryEscape("שבת") + "&expand=0&order=library",
		"search-forms-scope": "/v1/search?q=" + url.QueryEscape("שבת") + "&book=Genesis&book=Leviticus&order=library",
	} {
		rec := get(t, h, path, nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		must(t, os.WriteFile(filepath.Join(out, "server", name+".json"), rec.Body.Bytes(), 0o644))
	}
}

func TestLibraryRoutes(t *testing.T) {
	h, c := fixtureCorpus(t)
	if rec := get(t, h, "/v1/library", nil); rec.Code != 404 {
		t.Errorf("no library: %d", rec.Code)
	}
	dir := filepath.Join(c.Dir, "library")
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"format":1}`), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "ab.sfb"), []byte("SFB1...."), 0o644))
	// the listing is read when the server loads the build
	h, err := New(c)
	must(t, err)
	lib := get(t, h, "/v1/library", nil)
	if lib.Code != 200 || lib.Body.String() != `{"format":1}` {
		t.Errorf("manifest: %d %q", lib.Code, lib.Body.String())
	}
	// its ETag is its checksum, which /v1/manifest carries as "library"
	var m struct{ Library string }
	get(t, h, "/v1/manifest", &m)
	if etag := lib.Header().Get("ETag"); m.Library == "" || etag != `"`+m.Library+`"` || etag == `"test-build"` {
		t.Errorf("library ETag %s, manifest says %q", etag, m.Library)
	}
	rec := get(t, h, "/v1/library/ab.sfb", nil)
	if rec.Code != 200 || rec.Body.String() != "SFB1...." || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("file: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	req := httptest.NewRequest("GET", "/v1/library/ab.sfb", nil)
	req.Header.Set("Range", "bytes=4-")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 206 || rr.Body.String() != "...." {
		t.Errorf("range: %d %q", rr.Code, rr.Body.String())
	}
	// every kind of file the manifest names: books, index files, links, forms, dictionary
	for _, name := range []string{"ab.sfi", "ab.sfl", "ab.sff", "ab.dict"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
		if rec := get(t, h, "/v1/library/"+name, nil); rec.Code != 200 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	for _, p := range []string{"/v1/library/manifest.json", "/v1/library/..%2Fcatalog.json", "/v1/library/missing.sfb"} {
		if rec := get(t, h, p, nil); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}
