// Command sefaria-index writes the full-text index of a corpus build into
// <build>/search.sqlite (served by /v1/search). Run it after sefaria-build.
// See docs/SERVER_SPEC.md §6.6.
package main

import (
	"flag"
	"log"
	"path/filepath"
	"strings"
	"time"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/search"
)

func main() {
	root := flag.String("corpus", "/Volumes/KINGSTON/sefaria_dev/corpus", "corpus root (indexes the build named in CURRENT)")
	build := flag.String("build", "", "build directory (default: the one named in CURRENT)")
	out := flag.String("o", "", "output file (default: <build>/search.sqlite)")
	books := flag.String("books", "", "|-separated book titles to index, for experiments (default: all)")
	flag.Parse()

	start := time.Now()
	var c *corpus.Corpus
	var err error
	if *build != "" {
		c, err = corpus.Open(*build)
	} else {
		c, err = corpus.OpenCurrent(*root)
	}
	if err != nil {
		log.Fatal(err)
	}
	path := *out
	if path == "" {
		path = filepath.Join(c.Dir, "search.sqlite")
	}
	var only func(*catalog.Book) bool
	if *books != "" {
		set := map[string]bool{}
		for _, t := range strings.Split(*books, "|") {
			set[strings.TrimSpace(t)] = true
		}
		only = func(b *catalog.Book) bool { return set[b.Title] }
	}
	st, err := search.Write(c, path, only, func(lang string, i int) {
		if i%1000 == 999 {
			log.Printf("%s: %d books  %6.1fs", lang, i+1, time.Since(start).Seconds())
		}
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("%s: he %d rows, en %d rows, %.1fs", path, st.Rows["he"], st.Rows["en"], time.Since(start).Seconds())
}
