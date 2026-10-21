// Command sefaria-server serves a corpus build over HTTP (docs/SERVER_SPEC.md §6).
package main

import (
	"flag"
	"log"
	"log/slog"
	"net/http"
	"time"

	"sefaria/internal/api"
	"sefaria/internal/corpus"
)

func main() {
	root := flag.String("corpus", "/Volumes/KINGSTON/sefaria_dev/corpus", "corpus root (serves the build named in CURRENT)")
	addr := flag.String("addr", ":8080", "listen address")
	cert := flag.String("tls-cert", "", "TLS certificate file; with -tls-key, serves HTTPS (HTTP/2 and HTTP/1.1) instead of plain HTTP (HTTP/1.1 and h2c)")
	key := flag.String("tls-key", "", "TLS key file")
	rate := flag.Float64("rate-limit", api.LimitRate, "requests a second per client to /v1/search and /v1/links?with_text=1 (0: no limit)")
	flag.Parse()

	start := time.Now()
	c, err := corpus.OpenCurrent(*root)
	if err != nil {
		log.Fatal(err)
	}
	h, err := api.New(c, api.WithRateLimit(*rate, api.LimitBurst))
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("ready", "build", c.Catalog.BuildID, "books", len(c.Catalog.Books), "addr", *addr, "startup", time.Since(start).Round(time.Millisecond).String())
	srv := newServer(*addr, api.Logged(h))
	if *cert != "" || *key != "" {
		log.Fatal(srv.ListenAndServeTLS(*cert, *key))
	}
	log.Fatal(srv.ListenAndServe())
}

// newServer is the HTTP server for a handler. Over TLS it offers HTTP/2 (negotiated by ALPN,
// as the app's OkHttp asks for it) and HTTP/1.1. Plain HTTP serves HTTP/1.1 and also HTTP/2
// with prior knowledge (h2c), which debug builds of the app use against a local server.
// Behind Caddy, Caddy speaks HTTP/2 to the app and plain HTTP/1.1 to this server.
func newServer(addr string, h http.Handler) *http.Server {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	p.SetUnencryptedHTTP2(true)
	return &http.Server{Addr: addr, Handler: h, Protocols: p, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
}
