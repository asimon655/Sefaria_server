// Command sefaria-server serves a corpus build over HTTP (docs/SERVER_SPEC.md §6).
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"sefaria/internal/api"
	"sefaria/internal/assert"
	"sefaria/internal/corpus"
)

// shutdownWait is how long requests in flight get to finish after SIGTERM or
// SIGINT. Searches end within 2 s; a library file download is cut off and
// resumes from where it stopped (the app asks with Range).
const shutdownWait = 10 * time.Second

func main() {
	root := flag.String("corpus", "../corpus", "corpus root (serves the build CURRENT points to)")
	addr := flag.String("addr", ":8080", "listen address")
	cert := flag.String("tls-cert", "", "TLS certificate file; with -tls-key, serves HTTPS (HTTP/2 and HTTP/1.1) instead of plain HTTP (HTTP/1.1 and h2c)")
	key := flag.String("tls-key", "", "TLS key file")
	rate := flag.Float64("rate-limit", api.LimitRate, "requests a second per client to /v1/search, /v1/links?with_text=1 and /v1/text?full=1 (0: no limit)")
	proxies := flag.Int("proxies", 1, "reverse proxies in front, each adding to X-Forwarded-For: 1 behind Caddy, 2 with a CDN before it, 0 for none")
	flag.Parse()

	start := time.Now()
	c, err := corpus.OpenCurrent(*root)
	if err != nil {
		log.Fatal(err)
	}
	h, err := api.New(c, api.WithRateLimit(*rate, api.LimitBurst), api.WithProxies(*proxies))
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("ready", "build", c.Catalog.BuildID, "books", len(c.Catalog.Books), "addr", *addr,
		"startup", time.Since(start).Round(time.Millisecond).String(), "assertions", assert.On)
	srv := newServer(*addr, api.Logged(h))

	// On SIGTERM (systemd's stop) or SIGINT: stop accepting, let the requests in
	// flight finish, then exit, so a restart for a new build drops nothing.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	served := make(chan error, 1)
	go func() {
		if *cert != "" || *key != "" {
			served <- srv.ListenAndServeTLS(*cert, *key)
		} else {
			served <- srv.ListenAndServe()
		}
	}()
	select {
	case err := <-served:
		log.Fatal(err) // it never started, or stopped on its own
	case <-ctx.Done():
	}
	stop() // a second signal ends the process at once
	slog.Info("shutting down")
	wait, cancel := context.WithTimeout(context.Background(), shutdownWait)
	defer cancel()
	if err := srv.Shutdown(wait); err != nil {
		slog.Warn("shutdown: requests still running were cut off", "err", err)
		srv.Close()
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Warn("serve", "err", err)
	}
	if cl, ok := h.(io.Closer); ok {
		cl.Close()
	}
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
