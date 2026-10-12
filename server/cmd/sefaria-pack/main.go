// Command sefaria-pack writes the offline packs of a corpus build into
// <build>/packs/: one SQLite file per book plus index.json
// (served as /v1/packs). Run it after sefaria-build. See docs/SERVER_SPEC.md §7.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"sefaria/internal/api"
	"sefaria/internal/corpus"
	"sefaria/internal/pack"
)

func main() {
	root := flag.String("corpus", "/Volumes/KINGSTON/sefaria_dev/corpus", "corpus root (packs the build named in CURRENT)")
	build := flag.String("build", "", "build directory (default: the one named in CURRENT)")
	books := flag.String("books", "", "|-separated book titles to pack (default: all)")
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
	dir := filepath.Join(c.Dir, "packs")
	check(os.MkdirAll(dir, 0o755))

	var only map[string]bool
	if *books != "" {
		only = map[string]bool{}
		for _, t := range strings.Split(*books, "|") {
			only[strings.TrimSpace(t)] = true
		}
	}
	// A pack's file name is the book's position in the catalog: unique, and safe
	// on every file system. URLs carry the build id, so names may change per build.
	entries := make([]*pack.Entry, len(c.Catalog.Books))
	if only != nil { // a partial run keeps the other books' entries
		var old []*pack.Entry
		if b, err := os.ReadFile(filepath.Join(dir, "index.json")); err == nil {
			check(json.Unmarshal(b, &old))
		}
		for _, e := range old {
			if i, err := strconv.Atoi(strings.TrimSuffix(e.File, ".sqlite")); err == nil && i < len(entries) {
				entries[i] = e
			}
		}
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	for range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				b := c.Catalog.Books[i]
				e, err := pack.Build(h, c.Segments, c.Catalog.BuildID, b, c.Links != nil, dir, strconv.Itoa(i)+".sqlite")
				if err != nil {
					log.Fatalf("%s: %v", b.Title, err)
				}
				entries[i] = &e
				mu.Lock()
				done++
				if done%250 == 0 {
					log.Printf("%d books packed  %6.1fs", done, time.Since(start).Seconds())
				}
				mu.Unlock()
			}
		}()
	}
	for i, b := range c.Catalog.Books {
		if only == nil || only[b.Title] {
			jobs <- i
		}
	}
	close(jobs)
	wg.Wait()

	var index []*pack.Entry
	var bytes int64
	skipped := 0
	for _, e := range entries {
		if e != nil {
			index = append(index, e)
			bytes += e.Bytes
			skipped += e.Skipped
		}
	}
	f, err := os.Create(filepath.Join(dir, "index.json"))
	check(err)
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	check(enc.Encode(index))
	check(f.Close())
	log.Printf("%d packs, %.1f MB, %d oversized sections skipped, %.1fs",
		len(index), float64(bytes)/1e6, skipped, time.Since(start).Seconds())
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
