package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"sefaria/internal/bookfile"
	"sefaria/internal/search"
)

// sizes measures, on a whole library, what each normaliser and index layout
// would put on the phone's disk, one book at a time (nothing is kept but
// the totals and the vocabulary).
func sizes(args []string) {
	fs := flag.NewFlagSet("sizes", flag.ExitOnError)
	build := fs.String("build", "/home/user/data/full/CURRENT", "build directory")
	out := fs.String("out", "lab-sizes.json", "results file")
	workers := fs.Int("workers", 4, "parallel books")
	only := fs.String("only", "", "comma-separated variants (default: all)")
	fs.Parse(args)
	start := time.Now()
	lib, err := OpenLibrary(*build)
	check(err)
	log.Printf("opened %d books in %.0fs", len(lib.Books), time.Since(start).Seconds())
	type variant struct {
		key  string
		norm *Norm
		kind string // block, seg, tri
	}
	vs := []variant{
		{"v1/block", &Norm{Name: "v1"}, "block"},
		{"v1/seg", &Norm{Name: "v1"}, "seg"},
		{"v1/tri", &Norm{Name: "v1"}, "tri"},
		{"raw/block", &Norm{Name: "raw", Raw: true}, "block"},
		{"ktiv-mild/block", &Norm{Name: "ktiv-mild", Ktiv: "mild"}, "block"},
		{"ktiv-full/block", &Norm{Name: "ktiv-full", Ktiv: "full"}, "block"},
		{"marks-divine/block", &Norm{Name: "marks", Marks: true, Divine: true}, "block"},
		{"aramaic-alef/block", &Norm{Name: "alef", AramaicAlef: true}, "block"},
		{"v1/pair", &Norm{Name: "v1"}, "pair"},
	}
	if *only != "" {
		var keep []variant
		for _, v := range vs {
			if slices.Contains(strings.Split(*only, ","), v.key) {
				keep = append(keep, v)
			}
		}
		vs = keep
	}
	type tot struct {
		Index, Filter, Keys int64
	}
	var mu sync.Mutex
	totals := map[string]*tot{}
	for _, v := range vs {
		totals[v.key] = &tot{}
	}
	vocab := map[string]bool{}
	var textBytes, bookBytes, blocks, slots int64
	jobs := make(chan *Book)
	var wg sync.WaitGroup
	for range *workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range jobs {
				local := map[string]*tot{}
				words := map[string]map[uint64]struct{}{}
				voc := map[string]bool{}
				var tb, nb, ns int64
				for _, t := range sortedTexts(b) {
					lines := make([][]string, len(t.Blocks))
					for bi := range t.Blocks {
						lines[bi] = t.Lines(bi)
						for _, l := range lines[bi] {
							tb += int64(len(l) + 1)
						}
					}
					nb += int64(len(t.Blocks))
					ns += int64(t.Slots)
					toks := map[string][][][]string{} // norm -> block -> line -> tokens
					for _, v := range vs {
						if toks[v.norm.Name] != nil {
							continue
						}
						bt := make([][][]string, len(lines))
						for bi, ls := range lines {
							bt[bi] = make([][]string, len(ls))
							for j, l := range ls {
								bt[bi][j] = v.norm.Tokens(l)
							}
						}
						toks[v.norm.Name] = bt
					}
					for _, v := range vs {
						p := Postings{}
						ws := words[v.norm.Name]
						if ws == nil {
							ws = map[uint64]struct{}{}
							words[v.norm.Name] = ws
						}
						for bi, ls := range toks[v.norm.Name] {
							for j, tk := range ls {
								unit := int32(bi)
								if v.kind == "seg" {
									unit = int32(t.First(bi) + j)
								}
								for wi, w := range tk {
									if v.kind == "pair" && wi > 0 {
										p.add(pairHash(tk[wi-1], w), unit)
									}
									h := bookfile.Hash(w)
									ws[h] = struct{}{}
									if v.kind == "tri" {
										for _, g := range trigrams(w, false) {
											p.add(g, unit)
										}
									} else {
										p.add(h, unit)
									}
									if v.key == "v1/block" && search.IsHebrew(w) {
										voc[w] = true
									}
								}
							}
						}
						units := len(t.Blocks)
						if v.kind == "seg" {
							units = t.Slots
						}
						lt := local[v.key]
						if lt == nil {
							lt = &tot{}
							local[v.key] = lt
						}
						lt.Index += EncodedSize(p, units) + 160
						lt.Keys += int64(len(p))
					}
				}
				mu.Lock()
				for k, lt := range local {
					totals[k].Index += lt.Index
					totals[k].Keys += lt.Keys
				}
				for _, v := range vs {
					if v.kind == "block" {
						totals[v.key].Filter += FilterBytes(len(words[v.norm.Name]))
					}
				}
				for w := range voc {
					vocab[w] = true
				}
				textBytes += tb
				bookBytes += b.Bytes
				blocks += nb
				slots += ns
				mu.Unlock()
			}
		}()
	}
	for i, b := range lib.Books {
		if i%500 == 0 {
			log.Printf("book %d/%d (%.0fs)", i, len(lib.Books), time.Since(start).Seconds())
		}
		jobs <- b
	}
	close(jobs)
	wg.Wait()
	all := make([]string, 0, len(vocab))
	for w := range vocab {
		all = append(all, w)
	}
	slices.Sort(all)
	res := map[string]any{
		"books": len(lib.Books), "text_bytes": textBytes, "book_bytes": bookBytes, "blocks": blocks, "slots": slots,
		"variants": totals, "vocab_words": len(all), "vocab_zlib_bytes": zlibSize([]byte(strings.Join(all, "\n"))),
		"real_index_bytes": realIndexBytes(lib), "real_filter_bytes": realFilterBytes(lib), "forms_bytes": formsFileBytes(lib),
		"seconds": time.Since(start).Seconds(),
	}
	if fi, err := os.Stat(lib.Dir + "/../search.sqlite"); err == nil {
		res["server_fts5_bytes"] = fi.Size()
	}
	b, err := json.MarshalIndent(res, "", " ")
	check(err)
	check(os.WriteFile(*out, b, 0o644))
	log.Printf("%s", b)
}

func realIndexBytes(lib *Library) int64 {
	var n int64
	for _, b := range lib.Books {
		n += b.Entry.IndexBytes
	}
	return n
}

func realFilterBytes(lib *Library) int64 {
	if lib.Manifest.Filters == nil {
		return 0
	}
	return lib.Manifest.Filters.Bytes
}
