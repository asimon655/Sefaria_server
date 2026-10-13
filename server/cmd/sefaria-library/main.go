// Command sefaria-library writes the library of a corpus build into
// <build>/library/ (docs/SERVER_SPEC.md §7a): one zlib-compressed file per book,
// named by its sha256, the preset dictionary they share, the links file, and
// manifest.json (served as /v1/library). Run it after sefaria-build.
//
// The dictionary is trained once and kept in the corpus root (-dict): every
// book file depends on it, so retraining makes every book a new download.
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"sefaria/internal/api"
	"sefaria/internal/bookfile"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
)

func main() {
	root := flag.String("corpus", "/Volumes/KINGSTON/sefaria_dev/corpus", "corpus root (uses the build named in CURRENT)")
	build := flag.String("build", "", "build directory (default: the one named in CURRENT)")
	dictPath := flag.String("dict", "", "preset dictionary; trained and written there if missing (default: <corpus>/library.dict)")
	block := flag.Int("block", bookfile.Block, "bytes of text per block")
	workers := flag.Int("j", runtime.NumCPU(), "parallel books")
	flag.Parse()

	start := time.Now()
	var c *corpus.Corpus
	var err error
	if *build != "" {
		c, err = corpus.Open(*build)
	} else {
		c, err = corpus.OpenCurrent(*root)
	}
	check(err)
	h, err := api.New(c)
	check(err)
	if *dictPath == "" {
		*dictPath = filepath.Join(*root, "library.dict")
	}
	dict, err := os.ReadFile(*dictPath)
	if os.IsNotExist(err) {
		var texts [][]byte
		for _, b := range c.Catalog.Books {
			for _, v := range b.Versions {
				if v.Default {
					texts = append(texts, c.Lines(v, 0, b.Slots))
				}
			}
		}
		dict, err = bookfile.TrainDict(bookfile.Sample(texts, 30000, 4096))
		check(err)
		check(os.WriteFile(*dictPath, dict, 0o644))
		log.Printf("trained a new dictionary: %s (keep it; a new one changes every book file)", *dictPath)
	} else {
		check(err)
	}

	m, err := bookfile.BuildLibrary(c, filepath.Join(c.Dir, "library"), dict, *block, *workers, Meta(h))
	check(err)
	var total int64
	for _, e := range m.Books {
		total += e.Bytes
	}
	links := "no links"
	if m.Links != nil {
		links = fmt.Sprintf("links %.1f MB", float64(m.Links.Bytes)/1e6)
	}
	log.Printf("%d books, %.1f MB, %s, %.1fs", len(m.Books), float64(total)/1e6, links, time.Since(start).Seconds())
}

// Meta gives a book's /v1/books response from the handler itself, so the app
// reads the same metadata offline as online.
func Meta(h http.Handler) func(*catalog.Book) ([]byte, error) {
	return func(b *catalog.Book) ([]byte, error) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/books/"+url.PathEscape(b.Title), nil))
		if rec.Code != http.StatusOK {
			return nil, fmt.Errorf("/v1/books gave %d", rec.Code)
		}
		return rec.Body.Bytes(), nil
	}
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
