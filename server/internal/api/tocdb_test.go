package api

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// /v1/toc.sqlite holds the same tree as /v1/toc, gzipped when asked, with the build's ETag.
func TestTocSQLite(t *testing.T) {
	h := fixture(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/toc.sqlite", nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/vnd.sqlite3" || rec.Header().Get("ETag") != `"test-build"` {
		t.Fatalf("toc.sqlite: %d %v", rec.Code, rec.Header())
	}
	raw := rec.Body.Bytes()

	req := httptest.NewRequest("GET", "/v1/toc.sqlite", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("not gzipped: %v", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if unz, _ := io.ReadAll(zr); !bytes.Equal(unz, raw) {
		t.Fatal("gzip body differs from the plain one")
	}

	req = httptest.NewRequest("GET", "/v1/toc.sqlite", nil)
	req.Header.Set("If-None-Match", `"test-build"`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Errorf("etag: got %d", rec.Code)
	}

	db := openTocDB(t, raw)
	var version int
	var build string
	db.QueryRow(`PRAGMA user_version`).Scan(&version)
	db.QueryRow(`SELECT value FROM meta WHERE key = 'build_id'`).Scan(&build)
	if version != TocDBVersion || build != "test-build" {
		t.Errorf("user_version %d, build %q", version, build)
	}
}

func openTocDB(t *testing.T, raw []byte) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "toc.sqlite")
	must(t, os.WriteFile(path, raw, 0o644))
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	must(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}

// The rows give back the tree they were made from, in pre-order with parents.
func TestTocDBTree(t *testing.T) {
	src := `{"build_id":"b1","tree":[
	  {"kind":"category","en":"Tanakh","he":"תנ\"ך","desc":{"en":"The Bible","he":"התנ\"ך"},"short":{"en":"s","he":"ש"},"children":[
	    {"kind":"category","en":"Torah","he":"תורה","children":[
	      {"kind":"book","title":"Genesis","he":"בראשית","short":{"en":"Creation","he":"בריאה"}},
	      {"kind":"book","title":"Exodus","he":"שמות"}]},
	    {"kind":"category","en":"Commentary","he":"מפרשים","children":[
	      {"kind":"book","title":"Rashi on Genesis","he":"רש\"י על בראשית","dependent":true}]}]},
	  {"kind":"category","en":"Mishnah","he":"משנה","children":[{"kind":"book","title":"Mishnah Berakhot","he":"משנה ברכות"}]}]}`
	var want struct {
		Tree []tocJSONNode `json:"tree"`
	}
	must(t, json.Unmarshal([]byte(src), &want))
	raw, _, err := tocDB([]byte(src))
	must(t, err)
	db := openTocDB(t, raw)
	var build string
	db.QueryRow(`SELECT value FROM meta WHERE key = 'build_id'`).Scan(&build)
	if build != "b1" {
		t.Errorf("build %q", build)
	}

	// the tree back from the rows, as the app does
	rows, err := db.Query(`SELECT id, parent, kind, en, he, title, desc_en, desc_he, short_en, short_he, dependent FROM toc_node ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[int]*tocJSONNode{}
	children := map[int][]int{}
	var top []int
	for rows.Next() {
		var id int
		var parent sql.NullInt64
		var n tocJSONNode
		var d, s bilingual
		if err := rows.Scan(&id, &parent, &n.Kind, &n.En, &n.He, &n.Title, &d.En, &d.He, &s.En, &s.He, &n.Dependent); err != nil {
			t.Fatal(err)
		}
		if d != (bilingual{}) {
			n.Desc = &d
		}
		if s != (bilingual{}) {
			n.Short = &s
		}
		nodes[id] = &n
		if parent.Valid {
			children[int(parent.Int64)] = append(children[int(parent.Int64)], id)
		} else {
			top = append(top, id)
		}
	}
	var tree func(ids []int) []tocJSONNode
	tree = func(ids []int) []tocJSONNode {
		var out []tocJSONNode
		for _, id := range ids {
			n := *nodes[id]
			n.Children = tree(children[id])
			out = append(out, n)
		}
		return out
	}
	got := tree(top)
	if !reflect.DeepEqual(got, want.Tree) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want.Tree)
		t.Errorf("tree differs:\n got %s\nwant %s", g, w)
	}
	var parent, id int
	db.QueryRow(`SELECT id, parent FROM toc_node WHERE title = 'Rashi on Genesis'`).Scan(&id, &parent)
	if id != 5 || parent != 4 {
		t.Errorf("Rashi: id %d parent %d, want 5 under 4", id, parent)
	}
}
