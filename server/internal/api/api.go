// Package api serves the read-only HTTP API (docs/SERVER_SPEC.md §6).
package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"sefaria/internal/calendar"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

// MaxSegments is the largest text response without ?full=1.
const MaxSegments = 2000

type Server struct {
	c        *corpus.Corpus
	etag     string
	toc      []byte
	tocDB    []byte // toc as SQLite (/v1/toc.sqlite), and its gzip
	tocDBGz  []byte
	manifest []byte
	li       *linkIndex

	ix        *searchIndex       // nil when the build has no search.sqlite
	slotLinks [][]uint16         // by book index: each slot's link count (capped), for ranking
	forms     *search.Forms      // nil when the build has no hebrew_forms.tsv
	cal       *calendar.Calendar // nil when the build has no calendar.json
	titles    []titleEntry
	lim       *limiter
}

// Default rate limit of /v1/search and /v1/links?with_text=1, per client.
const (
	LimitRate  = 5
	LimitBurst = 30
)

// An Option configures New.
type Option func(*Server)

// WithRateLimit sets the per-client rate limit (requests a second, burst);
// a rate of 0 disables it, e.g. for load tests.
func WithRateLimit(rate, burst float64) Option {
	return func(s *Server) {
		if rate <= 0 {
			s.lim = nil
		} else {
			s.lim = newLimiter(rate, burst)
		}
	}
}

// New returns the API handler; wrap it in Logged to log requests.
func New(c *corpus.Corpus, opts ...Option) (http.Handler, error) {
	s := &Server{c: c, etag: `"` + c.Catalog.BuildID + `"`}
	var err error
	if s.toc, err = os.ReadFile(filepath.Join(c.Dir, "toc.json")); err != nil {
		return nil, err
	}
	if s.toc, err = markDependent(s.toc, c.Catalog); err != nil {
		return nil, fmt.Errorf("toc.json: %w", err)
	}
	if s.tocDB, s.tocDBGz, err = tocDB(s.toc); err != nil {
		return nil, fmt.Errorf("toc.sqlite: %w", err)
	}
	if s.manifest, err = os.ReadFile(filepath.Join(c.Dir, "manifest.json")); err != nil {
		return nil, err
	}
	if s.li, err = newLinkIndex(c.Catalog, s.toc); err != nil {
		return nil, err
	}
	if p := filepath.Join(c.Dir, "search.sqlite"); fileExists(p) {
		ix, err := search.Open(p)
		if err != nil {
			return nil, err
		}
		if s.ix, err = newSearchIndex(ix, c.Catalog); err != nil {
			ix.Close()
			return nil, err
		}
		s.slotLinks = slotLinks(c)
	}
	if p := filepath.Join(c.Dir, "hebrew_forms.tsv"); fileExists(p) {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		s.forms, err = search.ReadForms(f)
		f.Close()
		if err != nil {
			return nil, err
		}
	}
	if p := filepath.Join(c.Dir, "calendar.json"); fileExists(p) {
		if s.cal, err = loadCalendar(p, c.Catalog.BuildID); err != nil {
			return nil, err
		}
	}
	s.titles = titleEntries(c.Catalog)
	s.lim = newLimiter(LimitRate, LimitBurst)
	for _, o := range opts {
		o(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /v1/manifest", s.raw(func() []byte { return s.manifest }))
	mux.HandleFunc("GET /v1/toc", s.raw(func() []byte { return s.toc }))
	mux.HandleFunc("GET /v1/toc.sqlite", s.tocSQLite)
	mux.HandleFunc("GET /v1/books/{title}", s.book)
	mux.HandleFunc("GET /v1/text/{ref}", s.text)
	mux.HandleFunc("GET /v1/resolve", s.resolve)
	mux.HandleFunc("GET /v1/links/{ref}", s.limited(s.links, func(r *http.Request) bool { return r.URL.Query().Get("with_text") == "1" }))
	mux.HandleFunc("GET /v1/complete", s.complete)
	mux.HandleFunc("GET /v1/search", s.limited(s.search, nil))
	mux.HandleFunc("GET /v1/calendar", s.calendar)
	mux.HandleFunc("GET /v1/library", s.library)
	mux.HandleFunc("GET /v1/library/{file}", s.libraryFile)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return mux, nil
}

// ---- endpoints ----

func (s *Server) raw(body func() []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.send(w, r, http.StatusOK, body()) }
}

type versionInfo struct {
	ID      int    `json:"id"`
	Lang    string `json:"lang"`
	Title   string `json:"title"`
	He      string `json:"he,omitempty"`
	License string `json:"license,omitempty"`
	Source  string `json:"source,omitempty"`
	Default bool   `json:"default,omitempty"`
	Filled  int    `json:"filled"`
}

func publicVersion(v *catalog.Version) versionInfo {
	return versionInfo{v.ID, v.Lang, v.Title, v.He, v.License, v.Source, v.Default, v.Filled}
}

func (s *Server) book(w http.ResponseWriter, r *http.Request) {
	b := s.c.Catalog.BookByTitle(r.PathValue("title"))
	if b == nil {
		s.fail(w, r, http.StatusNotFound, "book_not_found", "unknown book "+strconv.Quote(r.PathValue("title")))
		return
	}
	vs := make([]versionInfo, len(b.Versions))
	for i, v := range b.Versions {
		vs[i] = publicVersion(v)
	}
	s.json(w, r, struct {
		*catalog.Book
		Versions []versionInfo `json:"versions"` // shadows the internal version fields
		// Positions in links.bin change with every build; leaving them out keeps the
		// response, and the library book files that store it, the same across builds.
		// (Zero and omitempty: a "-" tag would not shadow the embedded fields.)
		LinksOff  int `json:"links_off,omitempty"`
		LinksN    int `json:"links_n,omitempty"`
		LinksSpan int `json:"links_span,omitempty"`
	}{Book: b, Versions: vs})
}

type textSection struct {
	Ref   string   `json:"ref"`
	HeRef string   `json:"he_ref"`
	First int      `json:"first"` // number of the first segment in this section
	He    []string `json:"he,omitempty"`
	En    []string `json:"en,omitempty"`
	Links []int    `json:"link_counts,omitempty"` // links touching each segment
}

func (s *Server) text(w http.ResponseWriter, r *http.Request) {
	rf, start, end, ok := s.parse(w, r, r.PathValue("ref"))
	if !ok {
		return
	}
	if end-start > MaxSegments && r.URL.Query().Get("full") != "1" {
		s.fail(w, r, http.StatusBadRequest, "too_large",
			"ref has "+strconv.Itoa(end-start)+" segments; request a smaller ref or pass full=1")
		return
	}
	b := rf.Book
	versions := map[string]*catalog.Version{}
	for _, lang := range strings.Split(cmpOr(r.URL.Query().Get("lang"), "he"), ",") {
		if lang != "he" && lang != "en" {
			s.fail(w, r, http.StatusBadRequest, "bad_param", "lang must be he, en or he,en")
			return
		}
		v := b.DefaultVersion(lang)
		if id := r.URL.Query().Get(lang); id != "" {
			if v = versionByID(b, lang, id); v == nil {
				s.fail(w, r, http.StatusNotFound, "version_not_found", "no "+lang+" version "+id+" in "+b.Title)
				return
			}
		}
		if v != nil {
			versions[lang] = v
		}
	}

	var sections []textSection
	for slot := start; slot < end; {
		seg := ref.At(b, slot)
		sec := seg.Section()
		_, secEnd, _ := sec.Slots()
		chunkEnd := min(secEnd, end)
		ts := textSection{Ref: sec.URL(), HeRef: sec.Hebrew(), First: 1}
		if len(seg.Sections) > 0 {
			ts.First = seg.Number()
		}
		if v := versions["he"]; v != nil {
			ts.He = s.c.Segments(v, slot, chunkEnd)
		}
		if v := versions["en"]; v != nil {
			ts.En = s.c.Segments(v, slot, chunkEnd)
		}
		if s.c.Links != nil {
			ts.Links = s.counts(b, slot, chunkEnd)
		}
		sections = append(sections, ts)
		slot = chunkEnd
	}

	resp := struct {
		Ref      string                 `json:"ref"`
		HeRef    string                 `json:"he_ref"`
		Book     string                 `json:"book"`
		Versions map[string]versionInfo `json:"versions"`
		Sections []textSection          `json:"sections"`
		Prev     *string                `json:"prev"`
		Next     *string                `json:"next"`
	}{Ref: rf.URL(), HeRef: rf.Hebrew(), Book: b.Title, Versions: map[string]versionInfo{}, Sections: sections}
	for lang, v := range versions {
		resp.Versions[lang] = publicVersion(v)
	}
	if start > 0 {
		p := ref.At(b, start-1).Section().URL()
		resp.Prev = &p
	}
	if end < b.Slots {
		n := ref.At(b, end).Section().URL()
		resp.Next = &n
	}
	s.json(w, r, resp)
}

func versionByID(b *catalog.Book, lang, id string) *catalog.Version {
	n, err := strconv.Atoi(id)
	if err != nil {
		return nil
	}
	for _, v := range b.Versions {
		if v.ID == n && v.Lang == lang {
			return v
		}
	}
	return nil
}

// BookMeta gives a book's /v1/books response from handler h, for the library's
// book files: the app reads the same metadata offline as online.
func BookMeta(h http.Handler) func(*catalog.Book) ([]byte, error) {
	return func(b *catalog.Book) ([]byte, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/books/"+url.PathEscape(b.Title), nil))
		if rec.Code != http.StatusOK {
			return nil, fmt.Errorf("/v1/books/%s gave %d", b.Title, rec.Code)
		}
		return rec.Body.Bytes(), nil
	}
}

// GET /v1/toc.sqlite: the tree of /v1/toc as a SQLite file (testdata/toc_schema.sql), for the
// app to copy into its database. Gzipped once at load, at the best level.
func (s *Server) tocSQLite(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("ETag", s.etag)
	h.Set("Cache-Control", "public, max-age=86400, stale-while-revalidate=604800")
	h.Set("X-Build-Id", s.c.Catalog.BuildID)
	h.Set("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == s.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/vnd.sqlite3")
	body := s.tocDB
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		body = s.tocDBGz
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.Write(body)
}

// GET /v1/library: library/manifest.json as written by sefaria-library (§7).
func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	body, err := os.ReadFile(filepath.Join(s.c.Dir, "library", "manifest.json"))
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "not_found", "this build has no library files")
		return
	}
	s.send(w, r, http.StatusOK, body)
}

// libraryExts are the files a build's library directory serves (SERVER_SPEC §7).
var libraryExts = map[string]bool{".sfb": true, ".sfi": true, ".sfl": true, ".sff": true, ".sfw": true, ".dict": true}

// GET /v1/library/{file}: a book file, its index file, the links file, the forms table or the
// dictionary. Files are named by their sha256, so a name always means the same bytes:
// cacheable forever, by any CDN.
func (s *Server) libraryFile(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	if file != filepath.Base(file) || !libraryExts[filepath.Ext(file)] {
		s.fail(w, r, http.StatusNotFound, "not_found", "no such library file")
		return
	}
	path := filepath.Join(s.c.Dir, "library", file)
	if _, err := os.Stat(path); err != nil {
		s.fail(w, r, http.StatusNotFound, "not_found", "no such library file")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "missing q")
		return
	}
	rf, _, _, ok := s.parse(w, r, q)
	if !ok {
		return
	}
	kind := "segment"
	switch {
	case rf.IsRange():
		kind = "range"
	case len(rf.Sections) == 0 && rf.Node == rf.Book.Root:
		kind = "book"
	case len(rf.Sections) == 0:
		kind = "node"
	case len(rf.Sections) < len(rf.Node.AddressTypes):
		kind = "section"
	}
	s.json(w, r, map[string]string{"ref": rf.URL(), "human": rf.Human(), "he_ref": rf.Hebrew(), "book": rf.Book.Title, "kind": kind})
}

// parse resolves a ref and its slot range, writing an error response on failure.
func (s *Server) parse(w http.ResponseWriter, r *http.Request, input string) (ref.Ref, int, int, bool) {
	rf, err := ref.Parse(s.c.Catalog, input)
	if err == nil {
		var start, end int
		if start, end, err = rf.Slots(); err == nil {
			return rf, start, end, true
		}
	}
	switch {
	case errors.Is(err, ref.ErrUnknownTitle):
		s.fail(w, r, http.StatusNotFound, "ref_not_found", err.Error())
	case errors.Is(err, catalog.ErrOutOfRange):
		s.fail(w, r, http.StatusNotFound, "ref_out_of_range", input+": "+err.Error())
	default:
		s.fail(w, r, http.StatusBadRequest, "bad_ref", err.Error())
	}
	return ref.Ref{}, 0, 0, false
}

// ---- response helpers ----

func (s *Server) json(w http.ResponseWriter, r *http.Request, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // texts contain HTML; keep it readable
	if err := enc.Encode(v); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.send(w, r, http.StatusOK, buf.Bytes())
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	body, _ := json.Marshal(map[string]any{"error": map[string]string{"code": code, "message": msg}})
	w.Header().Set("Cache-Control", "no-store")
	s.write(w, r, status, body)
}

// send writes a cacheable 200 response: the ETag is the build id.
func (s *Server) send(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	h := w.Header()
	h.Set("ETag", s.etag)
	h.Set("Cache-Control", "public, max-age=86400, stale-while-revalidate=604800")
	if r.Header.Get("If-None-Match") == s.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	s.write(w, r, status, body)
}

func (s *Server) write(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Build-Id", s.c.Catalog.BuildID)
	h.Set("Vary", "Accept-Encoding")
	if len(body) > 1024 && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.WriteHeader(status)
		gz := gzipPool.Get().(*gzip.Writer)
		gz.Reset(w)
		gz.Write(body)
		gz.Close()
		gzipPool.Put(gz)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	w.Write(body)
}

// gzip writers are expensive to allocate (compressor state), so reuse them.
var gzipPool = sync.Pool{New: func() any {
	gz, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return gz
}}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- logging ----

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// Logged logs every request.
func Logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		slog.Info("request", "proto", r.Proto, "method", r.Method, "path", r.URL.RequestURI(), "status", sw.status, "ms", float64(time.Since(start).Microseconds())/1000)
	})
}

// markDependent sets "dependent": true on the tree's commentary and targum books
// (search.IsDependent), so an app can order downloaded books the way search does
// without reading each book's metadata. Done at load, so existing builds get it too.
func markDependent(toc []byte, c *catalog.Catalog) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(toc))
	dec.UseNumber()
	var t map[string]any
	if err := dec.Decode(&t); err != nil {
		return nil, err
	}
	var walk func(nodes any)
	walk = func(nodes any) {
		list, _ := nodes.([]any)
		for _, x := range list {
			n, _ := x.(map[string]any)
			if n == nil {
				continue
			}
			if n["kind"] == "book" {
				if title, _ := n["title"].(string); title != "" {
					if b := c.BookByTitle(title); b != nil && search.IsDependent(b) {
						n["dependent"] = true
					}
				}
			}
			walk(n["children"])
		}
	}
	walk(t["tree"])
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(t); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}
