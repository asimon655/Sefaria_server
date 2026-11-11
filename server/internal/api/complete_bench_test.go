package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"sefaria/internal/corpus"
)

// BenchmarkComplete times /v1/complete on a full build, a query per keystroke
// of a few typed titles: SEFARIA_CORPUS=<corpus root> go test ./internal/api -bench Complete -run '^$'.
func BenchmarkComplete(b *testing.B) {
	root := os.Getenv("SEFARIA_CORPUS")
	if root == "" {
		b.Skip("SEFARIA_CORPUS not set")
	}
	c, err := corpus.OpenCurrent(root)
	if err != nil {
		b.Fatal(err)
	}
	h, err := New(c, WithRateLimit(0, 0))
	if err != nil {
		b.Fatal(err)
	}
	for _, q := range []string{"b", "ber", "berakhot 2a", "s", "מ", "מנחה", "שולחן ערוך", "mishneh torah", "zzzz"} {
		b.Run(q, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/complete?limit=6&q="+url.QueryEscape(q), nil))
				if w.Code != http.StatusOK {
					b.Fatalf("%s: %d", q, w.Code)
				}
			}
		})
	}
}
