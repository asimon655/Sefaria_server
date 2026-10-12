package api

import (
	"bytes"
	"compress/zlib"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"sefaria/internal/pack"
)

// Packs hold the handler's own responses under the app's cache keys.
func TestPacks(t *testing.T) {
	h, c := fixtureCorpus(t)
	dir := filepath.Join(c.Dir, "packs")
	must(t, os.MkdirAll(dir, 0o755))
	gen, err := pack.Build(h, c.Segments, "test-build", c.Catalog.Books[0], true, dir, "0.sqlite")
	must(t, err)
	hag, err := pack.Build(h, c.Segments, "test-build", c.Catalog.Books[1], true, dir, "1.sqlite")
	must(t, err)
	if gen.URL != "/v1/b/test-build/packs/0.sqlite" || gen.Sections != 3 || gen.Segments != 7 || gen.Bytes == 0 || len(gen.SHA256) != 64 {
		t.Fatalf("Genesis entry = %+v", gen)
	}
	if again, err := pack.Build(h, c.Segments, "test-build", c.Catalog.Books[0], true, t.TempDir(), "0.sqlite"); err != nil || again.SHA256 != gen.SHA256 {
		t.Errorf("packing twice gives different bytes: %v", err)
	}
	if hag.Sections != 2 || hag.Segments != 3 {
		t.Fatalf("Haggadah entry = %+v", hag)
	}

	db, err := sql.Open("sqlite", filepath.Join(dir, "0.sqlite"))
	must(t, err)
	defer db.Close()
	var format, build string
	must(t, db.QueryRow("SELECT value FROM meta WHERE key = 'format'").Scan(&format))
	must(t, db.QueryRow("SELECT value FROM meta WHERE key = 'build_id'").Scan(&build))
	if format != "1" || build != "test-build" {
		t.Errorf("meta = %s %s", format, build)
	}
	for key, path := range map[string]string{
		"book:Genesis":             "/v1/books/Genesis",
		"text:Genesis.2|he=d,en=d": "/v1/text/Genesis.2?lang=he,en",
		"links:Genesis.1.1":        "/v1/links/Genesis.1.1",
		"links:Genesis.3.2":        "/v1/links/Genesis.3.2", // no links: stored anyway
	} {
		var z []byte
		if err := db.QueryRow("SELECT z FROM response WHERE key = ?", key).Scan(&z); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		zr, err := zlib.NewReader(bytes.NewReader(z))
		must(t, err)
		got, _ := io.ReadAll(zr)
		if want := get(t, h, path, nil).Body.Bytes(); !bytes.Equal(got, want) {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// The search slice: tokens by slot, and each slot's ref and place in its section.
	var slots []int
	rows, err := db.Query(`SELECT rowid FROM en WHERE en MATCH '"x"' ORDER BY rowid`)
	must(t, err)
	for rows.Next() {
		var s int
		must(t, rows.Scan(&s))
		slots = append(slots, s)
	}
	if len(slots) != 7 {
		t.Errorf("en slots = %v", slots)
	}
	var segRef, human, heRef, section string
	var i int
	must(t, db.QueryRow(`SELECT s.ref, s.human, s.he_ref, s.section, s.i FROM he JOIN seg s ON s.slot = he.rowid WHERE he MATCH '"he4"'`).Scan(&segRef, &human, &heRef, &section, &i))
	if segRef != "Genesis.2.2" || human != "Genesis 2:2" || heRef != "בראשית ב:ב" || section != "Genesis.2" || i != 1 {
		t.Errorf("seg = %s %s %s %s %d", segRef, human, heRef, section, i)
	}
	db2, err := sql.Open("sqlite", filepath.Join(dir, "1.sqlite"))
	must(t, err)
	defer db2.Close()
	var n int
	must(t, db2.QueryRow("SELECT count(*) FROM response WHERE key = 'text:Pesach_Haggadah,_Kadesh|he=d,en=d'").Scan(&n))
	if n != 1 {
		t.Errorf("complex book section key missing")
	}

	// listing and download
	var list []pack.Entry
	if rec := get(t, h, "/v1/packs", &list); rec.Code != 200 || len(list) != 0 {
		t.Fatalf("empty listing = %d %v", rec.Code, list)
	}
	idx, _ := json.Marshal([]pack.Entry{gen, hag})
	must(t, os.WriteFile(filepath.Join(dir, "index.json"), idx, 0o644))
	if get(t, h, "/v1/packs", &list); len(list) != 2 || list[0].Book != "Genesis" {
		t.Fatalf("listing = %v", list)
	}
	rec := get(t, h, "/v1/b/test-build/packs/0.sqlite", nil)
	if rec.Code != 200 || int64(rec.Body.Len()) != gen.Bytes || rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("download = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	req := httptest.NewRequest("GET", "/v1/b/test-build/packs/0.sqlite", nil)
	req.Header.Set("Range", "bytes=100-")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || int64(rr.Body.Len()) != gen.Bytes-100 {
		t.Errorf("range = %d, %d bytes", rr.Code, rr.Body.Len())
	}
	for _, p := range []string{"/v1/b/old-build/packs/0.sqlite", "/v1/b/test-build/packs/index.json", "/v1/b/test-build/packs/9.sqlite", "/v1/b/test-build/packs/..%2Fcatalog.json"} {
		if rec := get(t, h, p, nil); rec.Code != 404 {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
}
