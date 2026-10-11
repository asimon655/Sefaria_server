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
	flag.Parse()

	start := time.Now()
	c, err := corpus.OpenCurrent(*root)
	if err != nil {
		log.Fatal(err)
	}
	h, err := api.New(c)
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("ready", "build", c.Catalog.BuildID, "books", len(c.Catalog.Books), "addr", *addr, "startup", time.Since(start).Round(time.Millisecond).String())
	srv := &http.Server{Addr: *addr, Handler: api.Logged(h), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 2 * time.Minute}
	log.Fatal(srv.ListenAndServe())
}
