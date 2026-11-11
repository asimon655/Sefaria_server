// Package api serves the read-only HTTP API (docs/SERVER_SPEC.md §6).
package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"sefaria/internal/assert"
	"sefaria/internal/calendar"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

// MaxSegments is the largest text response without ?full=1.
const MaxSegments = 2000

type Server struct {
	c    *corpus.Corpus
	etag string
	toc  []byte // toc.json with the dependent flags, as /v1/toc serves it
	li   *linkIndex

	// Responses that are the same for every request: built and compressed once.
	manifest, tocJSON, tocDB *static
	library                  *static // nil when the build has no library files

	ix        *searchIndex       // nil when the build has no search.sqlite
	slotLinks [][]uint16         // by book index: each slot's link count (capped), for ranking
	searching chan struct{}      // a slot per search running now
	ranks     *rankCache         // the last rankings, for their next pages
	forms     *search.Forms      // nil when the build has no hebrew_forms.tsv
	cal       *calendar.Calendar // nil when the build has no calendar.json
	titles    []titleSuffix
	sections  []sectionEntry // named places inside books, for /v1/complete
	sectionIx sectionIndex   // sections by the words of their names
	lim       *limiter
	proxies   int // reverse proxies in front (each adds an X-Forwarded-For address)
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

// WithProxies says how many reverse proxies are in front of the server, each
// adding the address it saw to X-Forwarded-For: 1 behind Caddy (the default), 2
// with a CDN in front of Caddy, 0 when clients connect directly. The rate limit
// counts by the client's address, so a wrong number limits the proxy instead.
func WithProxies(n int) Option {
	return func(s *Server) { s.proxies = max(n, 0) }
}

// New returns the API handler; wrap it in Logged to log requests. Close it
// (it is an io.Closer) to release the search index.
func New(c *corpus.Corpus, opts ...Option) (http.Handler, error) {
	s := &Server{c: c, etag: `"` + c.Catalog.BuildID + `"`, proxies: 1}
	s.lim = newLimiter(LimitRate, LimitBurst)
	for _, o := range opts {
		o(s)
	}
	// The parts of a build load side by side: each reads its own file.
	var load loader
	libraryID := ""
	load.do(func() (err error) {
		if s.toc, err = os.ReadFile(filepath.Join(c.Dir, "toc.json")); err != nil {
			return err
		}
		if s.toc, err = markDependent(s.toc, c.Catalog); err != nil {
			return fmt.Errorf("toc.json: %w", err)
		}
		s.tocJSON = newStatic(s.toc, jsonType, s.etag, cacheDay)
		s.li, err = newLinkIndex(c.Catalog, s.toc)
		return err
	})
	load.do(func() error {
		// its own read of toc.json: the dependent flags are all it waits for
		toc, err := os.ReadFile(filepath.Join(c.Dir, "toc.json"))
		if err == nil {
			toc, err = markDependent(toc, c.Catalog)
		}
		if err != nil {
			return fmt.Errorf("toc.json: %w", err)
		}
		db, err := tocDB(toc)
		if err != nil {
			return fmt.Errorf("toc.sqlite: %w", err)
		}
		s.tocDB = newStatic(db, "application/vnd.sqlite3", s.etag, cacheDay)
		return nil
	})
	load.do(func() error {
		// The listing's ETag is its own checksum, not the build id: the library
		// step can run again on a build, and the app must then see the new listing.
		body, err := os.ReadFile(filepath.Join(c.Dir, "library", "manifest.json"))
		if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		libraryID = hex.EncodeToString(sum[:8])
		s.library = newStatic(body, jsonType, `"`+libraryID+`"`, cacheDay)
		return nil
	})
	load.do(func() error {
		p := filepath.Join(c.Dir, "search.sqlite")
		if !fileExists(p) {
			return nil
		}
		// a search holds a cursor per bucket (library order) and asks for the idf
		slots := runtime.GOMAXPROCS(0)
		ix, err := search.Open(p, slots*(search.Buckets+1))
		if err != nil {
			return err
		}
		if s.ix, err = newSearchIndex(ix, c.Catalog); err != nil {
			ix.Close()
			return err
		}
		s.searching = make(chan struct{}, slots)
		s.ranks = newRankCache(rankCacheSize)
		return nil
	})
	load.do(func() error {
		if fileExists(filepath.Join(c.Dir, "search.sqlite")) {
			s.slotLinks = slotLinks(c)
		}
		return nil
	})
	load.do(func() error {
		f, err := os.Open(filepath.Join(c.Dir, "hebrew_forms.tsv"))
		if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		defer f.Close()
		s.forms, err = search.ReadForms(f)
		return err
	})
	load.do(func() (err error) {
		if p := filepath.Join(c.Dir, "calendar.json"); fileExists(p) {
			s.cal, err = loadCalendar(p, c.Catalog.BuildID)
		}
		return err
	})
	load.do(func() error { s.titles = titleSuffixes(c.Catalog); return nil })
	load.do(func() error {
		s.sections = sectionEntries(c.Catalog)
		s.sectionIx = newSectionIndex(s.sections)
		return nil
	})
	if err := load.wait(); err != nil {
		s.Close()
		return nil, err
	}
	manifest, err := os.ReadFile(filepath.Join(c.Dir, "manifest.json"))
	if err == nil {
		manifest, err = withLibraryID(manifest, libraryID)
	}
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	// The manifest is how a client learns that the build changed, so it is asked
	// for every time (no-cache); an unchanged one still costs only a 304.
	s.manifest = newStatic(manifest, jsonType, `"`+c.Catalog.BuildID+"-"+libraryID+`"`, "no-cache")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /v1/manifest", s.static(func() *static { return s.manifest }))
	mux.HandleFunc("GET /v1/toc", s.static(func() *static { return s.tocJSON }))
	mux.HandleFunc("GET /v1/toc.sqlite", s.static(func() *static { return s.tocDB }))
	mux.HandleFunc("GET /v1/books/{title}", s.book)
	mux.HandleFunc("GET /v1/text/{ref}", s.limited(s.text, func(r *http.Request) bool { return r.URL.Query().Get("full") == "1" }))
	mux.HandleFunc("GET /v1/resolve", s.resolve)
	mux.HandleFunc("GET /v1/links/{ref}", s.limited(s.links, func(r *http.Request) bool { return r.URL.Query().Get("with_text") == "1" }))
	mux.HandleFunc("GET /v1/complete", s.complete)
	mux.HandleFunc("GET /v1/search", s.limited(s.search, nil))
	mux.HandleFunc("GET /v1/calendar", s.calendar)
	mux.HandleFunc("GET /v1/library", s.static(func() *static { return s.library }))
	mux.HandleFunc("GET /v1/library/{file}", s.libraryFile)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return &handler{mux, s}, nil
}

// handler is the API's routes and what they hold open.
type handler struct {
	http.Handler
	s *Server
}

// Close releases the search index. Call it once no request is running.
func (h *handler) Close() error { return h.s.Close() }

func (s *Server) Close() error {
	if s.ix != nil {
		return s.ix.Close()
	}
	return nil
}

// loader runs the steps of a load side by side and keeps the first error.
type loader struct {
	wg   sync.WaitGroup
	once sync.Once
	err  error
}

func (l *loader) do(f func() error) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		if err := f(); err != nil {
			l.once.Do(func() { l.err = err })
		}
	}()
}

func (l *loader) wait() error {
	l.wg.Wait()
	return l.err
}

// withLibraryID adds "library" (the listing's checksum, the ETag of /v1/library;
// "" for a build without library files) to manifest.json, so the one request an
// app makes at start tells it whether its stored listing is still the server's.
func withLibraryID(manifest []byte, id string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(manifest))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	m["library"] = id
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// ---- static responses ----

const (
	jsonType = "application/json; charset=utf-8"
	cacheDay = "public, max-age=86400, stale-while-revalidate=604800"
)

// A static is a response that is the same for every request while the server
// runs: its body, the body gzipped once at the best level (nil when that
// isn't smaller), and its headers.
type static struct {
	body, gz           []byte
	ctype, etag, cache string
}

func newStatic(body []byte, ctype, etag, cache string) *static {
	st := &static{body: body, ctype: ctype, etag: etag, cache: cache}
	if len(body) > gzipMin {
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		zw.Write(body)
		zw.Close()
		if buf.Len() < len(body) {
			st.gz = buf.Bytes()
		}
	}
	return st
}

// static serves the static that get returns; nil is a build without it.
func (s *Server) static(get func() *static) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st := get()
		if st == nil {
			s.fail(w, r, http.StatusNotFound, "not_found", "this build doesn't have it")
			return
		}
		h := w.Header()
		h.Set("ETag", st.etag)
		h.Set("Cache-Control", st.cache)
		h.Set("X-Build-Id", s.c.Catalog.BuildID)
		h.Set("Vary", "Accept-Encoding")
		if etagMatch(r.Header.Get("If-None-Match"), st.etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Type", st.ctype)
		body := st.body
		if st.gz != nil && acceptsGzip(r) {
			h.Set("Content-Encoding", "gzip")
			body = st.gz
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body)
	}
}

// etagMatch reports whether an If-None-Match header names etag. The header may
// list several, or be "*"; a cache in between may have made ours weak (W/"…"),
// which still matches: the comparison is the weak one of RFC 9110.
func etagMatch(header, etag string) bool {
	for header != "" {
		var t string
		t, header, _ = strings.Cut(header, ",")
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == etag {
			return true
		}
	}
	return false
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

// ---- endpoints ----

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
		if assert.On {
			n := chunkEnd - slot
			assert.That(n > 0, "%s: an empty section at slot %d", sec.URL(), slot)
			assert.That((ts.He == nil || len(ts.He) == n) && (ts.En == nil || len(ts.En) == n) && (ts.Links == nil || len(ts.Links) == n),
				"%s: %d slots, but %d he, %d en, %d link counts", sec.URL(), n, len(ts.He), len(ts.En), len(ts.Links))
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
	assert.That(status == http.StatusOK, "send is for 200 responses, not %d: an error must not be cached", status)
	h := w.Header()
	h.Set("ETag", s.etag)
	h.Set("Cache-Control", cacheDay)
	if etagMatch(r.Header.Get("If-None-Match"), s.etag) {
		h.Set("X-Build-Id", s.c.Catalog.BuildID)
		h.Set("Vary", "Accept-Encoding")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	s.write(w, r, status, body)
}

// gzipMin is the smallest body worth compressing.
const gzipMin = 1024

func (s *Server) write(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", jsonType)
	h.Set("X-Build-Id", s.c.Catalog.BuildID)
	h.Set("Vary", "Accept-Encoding")
	if len(body) > gzipMin && acceptsGzip(r) {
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

// Unwrap lets http.ResponseController reach the connection (Flush, deadlines).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// ReadFrom keeps the connection's own ReadFrom in reach: without it a library
// file is copied through a buffer here instead of sent by the kernel (sendfile).
func (w *statusWriter) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, r)
}

// Logged logs every request.
func Logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		// A panic is a bug (or a failed assertion): log it with the request and
		// answer 500, rather than cut the connection, which a client reads as
		// "no network" and answers by going offline.
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				slog.Error("panic", "path", r.URL.RequestURI(), "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				if sw.status == http.StatusOK && w.Header().Get("Content-Type") == "" {
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("Content-Type", jsonType)
					w.WriteHeader(http.StatusInternalServerError)
					w.Write([]byte(`{"error":{"code":"internal","message":"internal error"}}`))
				}
			}
		}()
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
