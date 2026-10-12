// Package pack writes offline packs (docs/SERVER_SPEC.md §7): one SQLite file per
// book holding the API's own responses, keyed exactly like the app's response
// cache ("book:Genesis", "text:Genesis.1|he=d,en=d", "links:Genesis.1.1"). The app
// reads a pack before its cache and the network, so offline reading behaves the
// same as online and the server stays the only place that shapes responses.
//
// Each response is stored zlib-compressed (column z), so a pack takes about its
// download size on the device and is used as downloaded, with no unpacking step.
//
// For offline search a pack also holds the book's slice of the search index
// (package search): FTS5 tables he and en with rowid = slot, and seg, which
// maps a slot to its ref (as /v1/search shows it) and to its position in the
// stored section response, so the app cuts snippets from text it already has.
package pack

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"

	_ "modernc.org/sqlite"

	"sefaria/internal/catalog"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

// Format is the pack schema version; the app refuses packs of another format.
const Format = 1

// Entry describes one pack in packs/index.json (served as /v1/packs).
type Entry struct {
	Book     string `json:"book"`
	He       string `json:"he"`
	File     string `json:"file"` // name under packs/
	URL      string `json:"url"`  // download path: /v1/b/<build>/packs/<file>
	Bytes    int64  `json:"bytes"`
	SHA256   string `json:"sha256"`
	Sections int    `json:"sections"`
	Segments int    `json:"segments"`
	Skipped  int    `json:"skipped,omitempty"` // sections the API refuses (too large); the app can't open them either
}

const schema = `
CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE response(key TEXT PRIMARY KEY, z BLOB NOT NULL);
CREATE TABLE seg(slot INTEGER PRIMARY KEY, ref TEXT NOT NULL, human TEXT NOT NULL, he_ref TEXT NOT NULL, section TEXT NOT NULL, i INTEGER NOT NULL);
`

// Segments returns the segments of slots [start, end) of a version (corpus.Corpus.Segments).
type Segments func(v *catalog.Version, start, end int) []string

// Build writes the pack of book b to <dir>/<file>, getting every response from h,
// the API handler, and the text to index from segs.
func Build(h http.Handler, segs Segments, buildID string, b *catalog.Book, withLinks bool, dir, file string) (Entry, error) {
	e := Entry{Book: b.Title, He: b.He, File: file, URL: "/v1/b/" + buildID + "/packs/" + file}
	tmp := fmt.Sprintf("%s/%s.tmp", dir, file)
	os.Remove(tmp)
	defer os.Remove(tmp)
	db, err := sql.Open("sqlite", tmp)
	if err != nil {
		return e, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF;" + schema + search.Schema("he") + search.Schema("en")); err != nil {
		return e, err
	}
	tx, err := db.Begin()
	if err != nil {
		return e, err
	}
	defer tx.Rollback()
	put, err := tx.Prepare("INSERT INTO response(key, z) VALUES(?, ?)")
	if err != nil {
		return e, err
	}
	putSeg, err := tx.Prepare("INSERT INTO seg(slot, ref, human, he_ref, section, i) VALUES(?, ?, ?, ?, ?, ?)")
	if err != nil {
		return e, err
	}
	putTok := map[string]*sql.Stmt{}
	for _, lang := range search.Langs {
		if putTok[lang], err = tx.Prepare("INSERT INTO " + lang + "(rowid, t) VALUES(?, ?)"); err != nil {
			return e, err
		}
	}
	// index adds the searchable segments of a stored section.
	index := func(sec ref.Ref, start, end int) error {
		found := make([]bool, end-start)
		for _, lang := range search.Langs {
			v := b.DefaultVersion(lang)
			if v == nil {
				continue
			}
			for i, s := range segs(v, start, end) {
				if t := search.Normalize(s); t != "" {
					if _, err := putTok[lang].Exec(start+i, t); err != nil {
						return err
					}
					found[i] = true
				}
			}
		}
		for i, ok := range found {
			if ok {
				r := ref.At(b, start+i)
				if _, err := putSeg.Exec(start+i, r.URL(), r.Human(), r.Hebrew(), sec.URL(), i); err != nil {
					return err
				}
			}
		}
		return nil
	}
	get := func(path string) ([]byte, int) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Body.Bytes(), rec.Code
	}
	var z bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
	add := func(key, path string) (bool, error) {
		body, code := get(path)
		if code != http.StatusOK {
			return false, nil
		}
		z.Reset()
		zw.Reset(&z)
		zw.Write(body)
		zw.Close()
		_, err := put.Exec(key, z.Bytes())
		return true, err
	}

	// No timestamps and a fixed order: packing the same build twice gives the same
	// bytes, so a published sha256 never goes stale.
	for _, kv := range [][2]string{{"format", strconv.Itoa(Format)}, {"build_id", buildID}, {"book", b.Title}, {"he", b.He}} {
		if _, err := tx.Exec("INSERT INTO meta(key, value) VALUES(?, ?)", kv[0], kv[1]); err != nil {
			return e, err
		}
	}
	if ok, err := add("book:"+b.Title, "/v1/books/"+url.PathEscape(b.Title)); err != nil || !ok {
		return e, fmt.Errorf("book %s: %v", b.Title, err)
	}
	// Sections, as the reader requests them (both languages, default versions).
	for slot := 0; slot < b.Slots; {
		sec := ref.At(b, slot).Section()
		start, end, err := sec.Slots()
		if err != nil {
			return e, fmt.Errorf("%s slot %d: %w", b.Title, slot, err)
		}
		u := sec.URL()
		ok, err := add("text:"+u+"|he=d,en=d", "/v1/text/"+url.PathEscape(u)+"?lang=he,en")
		if err != nil {
			return e, err
		}
		if ok {
			e.Sections++
			if err := index(sec, start, end); err != nil {
				return e, err
			}
		} else {
			e.Skipped++
		}
		slot = end
	}
	// Connections of every segment (without text), including empty ones, so a
	// missing key never sends the app to the network for a downloaded book.
	if withLinks {
		for slot := 0; slot < b.Slots; slot++ {
			seg := ref.At(b, slot)
			if !seg.Node.IsJagged() || len(seg.Sections) != len(seg.Node.AddressTypes) {
				continue
			}
			u := seg.URL()
			ok, err := add("links:"+u, "/v1/links/"+url.PathEscape(u))
			if err != nil {
				return e, err
			}
			if ok {
				e.Segments++
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return e, err
	}
	for _, lang := range search.Langs {
		if _, err := db.Exec("INSERT INTO " + lang + "(" + lang + ") VALUES('optimize')"); err != nil {
			return e, err
		}
	}
	if _, err := db.Exec("VACUUM"); err != nil {
		return e, err
	}
	if err := db.Close(); err != nil {
		return e, err
	}
	dst := fmt.Sprintf("%s/%s", dir, file)
	if err := os.Rename(tmp, dst); err != nil {
		return e, err
	}
	e.Bytes, e.SHA256, err = hashFile(dst)
	return e, err
}

func hashFile(path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return n, hex.EncodeToString(h.Sum(nil)), err
}
