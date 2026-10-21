// Command sefaria-build turns a Sefaria mongodump into a corpus build, all the
// way to what the server serves (docs/SERVER_SPEC.md §4–7a). Steps, in order:
//
//	corpus    catalog.json, toc.json, text.txt, offsets.bin, links.bin, manifest.json, report
//	calendar  calendar.json (the dump's learning schedules)
//	lexicon   hebrew_forms.tsv (Hebrew word forms for search, from word_form and lexicon_entry)
//	index     search.sqlite (full-text index)
//	library   library/ (the app's downloadable book files and links file)
//	check     invariants, golden refs, and every library file read back
//
// The corpus step makes a new build directory; the others run on it, or with
// -steps and -build on an existing build. <out>/CURRENT (a symlink) points to the new build
// only once every step has passed.
package main

import (
	"cmp"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/api"
	"sefaria/internal/bookfile"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/ref"
	"sefaria/internal/search"
)

var allSteps = []string{"corpus", "calendar", "lexicon", "index", "library", "check"}

type options struct {
	dump, out, langs, books, excludeLicense string
}

func main() {
	var o options
	flag.StringVar(&o.dump, "dump", "/Volumes/KINGSTON/sefaria_data/dump/sefaria", "mongodump directory")
	flag.StringVar(&o.out, "out", "../corpus", "corpus directory (a build subdirectory is created)")
	flag.StringVar(&o.langs, "langs", "he,en", "comma-separated version languages to include")
	flag.StringVar(&o.books, "books", "", "|-separated book titles to include (default: all)")
	flag.StringVar(&o.excludeLicense, "exclude-license", "", "comma-separated license prefixes to exclude (e.g. CC-BY-NC,Copyright)")
	steps := flag.String("steps", strings.Join(allSteps, ","), "comma-separated steps to run, in order: "+strings.Join(allSteps, ", "))
	build := flag.String("build", "", "existing build directory for steps after corpus (default: <out>/CURRENT)")
	dictPath := flag.String("dict", "", "library dictionary; trained and written there if missing (default: <out>/library.dict)")
	flag.Parse()

	run := set(*steps)
	for s := range run {
		if !slices.Contains(allSteps, s) {
			log.Fatalf("unknown step %q (steps: %s)", s, strings.Join(allSteps, ", "))
		}
	}
	start := time.Now()
	dir := *build
	switch {
	case run["corpus"]:
		if dir != "" {
			log.Fatal("-build names an existing build; the corpus step makes a new one")
		}
		dir = buildCorpus(o)
	case dir == "":
		var err error
		dir, err = filepath.EvalSymlinks(filepath.Join(o.out, "CURRENT"))
		check(err)
	}
	if run["calendar"] {
		check(buildCalendar(o.dump, dir))
		log.Printf("%-40s %6.1fs", "calendar", time.Since(start).Seconds())
	}
	if run["lexicon"] {
		buildLexicon(o.dump, dir)
		log.Printf("%-40s %6.1fs", "lexicon", time.Since(start).Seconds())
	}
	if run["index"] {
		buildIndex(dir)
		log.Printf("%-40s %6.1fs", "index", time.Since(start).Seconds())
	}
	if run["library"] {
		buildLibrary(o.out, dir, *dictPath)
		log.Printf("%-40s %6.1fs", "library", time.Since(start).Seconds())
	}
	if run["check"] {
		if fails := checkBuild(dir); fails > 0 {
			log.Fatalf("check: %d failures; CURRENT not changed", fails)
		}
	}
	if run["corpus"] {
		// Symlink to a temp name, then rename over CURRENT, so it always points at a build.
		tmp := filepath.Join(o.out, "CURRENT.tmp")
		os.Remove(tmp)
		check(os.Symlink(filepath.Base(dir), tmp))
		check(os.Rename(tmp, filepath.Join(o.out, "CURRENT")))
		log.Printf("CURRENT = %s", filepath.Base(dir))
	}
	log.Printf("%-40s %6.1fs", "done: "+dir, time.Since(start).Seconds())
}

func buildIndex(dir string) {
	c, err := corpus.Open(dir)
	check(err)
	start := time.Now()
	st, err := search.Write(c, filepath.Join(dir, "search.sqlite"), nil, func(lang string, i int) {
		if i%1000 == 999 {
			log.Printf("index %s: %d books  %6.1fs", lang, i+1, time.Since(start).Seconds())
		}
	})
	check(err)
	log.Printf("search.sqlite: he %d rows, en %d rows", st.Rows["he"], st.Rows["en"])
}

// buildLibrary writes <dir>/library. The dictionary is trained once and kept in
// the corpus root: every book file depends on it, so retraining makes every book
// a new download for the app.
func buildLibrary(root, dir, dictPath string) {
	c, err := corpus.Open(dir)
	check(err)
	h, err := api.New(c)
	check(err)
	if dictPath == "" {
		dictPath = filepath.Join(root, "library.dict")
	}
	dict, err := os.ReadFile(dictPath)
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
		check(os.WriteFile(dictPath, dict, 0o644))
		log.Printf("trained a new dictionary: %s (keep it; a new one changes every book file)", dictPath)
	} else {
		check(err)
	}
	m, err := bookfile.BuildLibrary(c, filepath.Join(dir, "library"), dict, bookfile.Block, runtime.NumCPU(), api.BookMeta(h))
	check(err)
	var total int64
	for _, e := range m.Books {
		total += e.Bytes
	}
	links := "no links"
	if m.Links != nil {
		links = fmt.Sprintf("links %.1f MB", float64(m.Links.Bytes)/1e6)
	}
	log.Printf("library: %d books, %.1f MB, %s", len(m.Books), float64(total)/1e6, links)
}

// buildCorpus reads the dump and writes a new build directory, returning it.
func buildCorpus(o options) string {
	start := time.Now()
	rep := newReport()
	step := func(msg string) { log.Printf("%-40s %6.1fs", msg, time.Since(start).Seconds()) }

	terms, err := loadTerms(o.dump + "/term.bson")
	check(err)
	cats, err := loadCategories(o.dump + "/category.bson")
	check(err)
	var only map[string]bool
	if o.books != "" {
		only = map[string]bool{}
		for _, t := range strings.Split(o.books, "|") {
			only[strings.TrimSpace(t)] = true
		}
	}
	allBooks, rawAlts, err := loadBooks(o.dump+"/index.bson", terms, only, rep)
	check(err)
	for _, s := range rep.Samples["unsupported_book"] {
		if strings.Contains(s, "unknown address type") {
			log.Fatalf("unknown address type, add it to knownAddressTypes and ref labels: %s", s)
		}
	}
	step(fmt.Sprintf("index: %d books", len(allBooks)))

	// Pass 1: shapes and version metadata.
	byTitle := map[string]*catalog.Book{}
	for _, b := range allBooks {
		byTitle[b.Title] = b
	}
	langSet := set(o.langs)
	excluded := strings.Split(o.excludeLicense, ",")
	shapes := map[*catalog.Book]map[*catalog.Node]*catalog.Shape{}
	var versions []*versionInfo
	textsPath := o.dump + "/texts.bson"
	err = eachDoc(textsPath, func(off int64, doc bson.Raw) error {
		title := str(doc, "title")
		b := byTitle[title]
		if b == nil {
			rep.Counts["version_without_book"]++
			return nil
		}
		lang := cmp.Or(str(doc, "actualLanguage"), str(doc, "language"))
		if !langSet[lang] {
			rep.Counts["version_lang_skipped"]++
			return nil
		}
		license := str(doc, "license")
		for _, p := range excluded {
			if p != "" && strings.HasPrefix(license, p) {
				rep.add("version_license_excluded", title+" / "+str(doc, "versionTitle"))
				return nil
			}
		}
		if shapes[b] == nil {
			shapes[b] = map[*catalog.Node]*catalog.Shape{}
		}
		w := &walker{rep: rep, book: title, shapes: shapes[b]}
		w.node(b.Root, doc.Lookup("chapter"))
		if w.filled == 0 {
			rep.add("version_empty", title+" / "+str(doc, "versionTitle"))
			return nil
		}
		prio, _ := doc.Lookup("priority").AsFloat64OK()
		isPrimary, _ := doc.Lookup("isPrimary").BooleanOK()
		versions = append(versions, &versionInfo{
			book: b, isPrimary: isPrimary, docOff: off,
			v: &catalog.Version{
				Lang: lang, Title: str(doc, "versionTitle"), He: str(doc, "versionTitleInHebrew"),
				License: license, Source: str(doc, "versionSource"), Priority: prio, Filled: w.filled,
			},
		})
		return nil
	})
	check(err)
	step(fmt.Sprintf("pass 1: %d versions", len(versions)))

	// Layout: assign slot ranges; drop books without text.
	var withText []*catalog.Book
	for _, b := range allBooks {
		attachShapes(b.Root, shapes[b])
		if b.Slots = b.Root.Layout(0); b.Slots > 0 {
			withText = append(withText, b)
		} else {
			rep.add("book_without_text", b.Title)
		}
	}

	// Default version per (book, lang): among versions covering at least half of
	// the best-covered version, take the highest priority, then isPrimary, then
	// most filled segments, then title. Without the coverage rule a high-priority
	// partial translation (a few chapters) would become the default.
	byBook := map[*catalog.Book][]*versionInfo{}
	for _, vi := range versions {
		byBook[vi.book] = append(byBook[vi.book], vi)
	}
	for _, vs := range byBook {
		maxFilled := map[string]int{}
		for _, vi := range vs {
			maxFilled[vi.v.Lang] = max(maxFilled[vi.v.Lang], vi.v.Filled)
		}
		candidate := func(vi *versionInfo) int { return btoi(vi.v.Filled*2 >= maxFilled[vi.v.Lang]) }
		slices.SortFunc(vs, func(a, b *versionInfo) int {
			return cmp.Or(cmp.Compare(a.v.Lang, b.v.Lang), -cmp.Compare(candidate(a), candidate(b)),
				-cmp.Compare(a.v.Priority, b.v.Priority), -cmp.Compare(btoi(a.isPrimary), btoi(b.isPrimary)),
				-cmp.Compare(a.v.Filled, b.v.Filled), cmp.Compare(a.v.Title, b.v.Title))
		})
		for i, vi := range vs {
			vi.v.Default = i == 0 || vs[i-1].v.Lang != vi.v.Lang
		}
	}

	slugs := map[string]bool{}
	for _, b := range withText {
		for _, a := range b.Authors {
			slugs[a] = true
		}
	}
	authors, err := loadAuthorNames(o.dump+"/topics.bson", slugs)
	check(err)
	nameBooks(withText, cats, terms, authors)

	toc, ordered := buildTOC(withText, cats, terms)
	step(fmt.Sprintf("layout + toc: %d books with text", len(ordered)))

	buildID := dumpDate(textsPath) + "-" + start.UTC().Format("20060102T1504")
	dir := filepath.Join(o.out, buildID)
	check(os.MkdirAll(dir, 0o755))

	// Pass 2: text.txt and offsets.bin in TOC order.
	check(writeText(dir, textsPath, ordered, byBook, rep))
	step("pass 2: text written")

	c := &catalog.Catalog{BuildID: buildID, Books: ordered}
	c.Link()
	convertAltStructs(c, rawAlts, terms, rep)

	check(buildLinks(o.dump+"/links.bson", o.dump+"/index.bson", dir, c, rep))
	step(fmt.Sprintf("links: %v records, %v%% of links resolved", rep.Stats["link_records"], rep.Stats["links_resolved_pct"]))

	check(catalog.Save(filepath.Join(dir, "catalog.json"), c))
	check(writeJSON(filepath.Join(dir, "toc.json"), map[string]any{"build_id": buildID, "tree": toc}))
	nVersions, slots := 0, 0
	for _, b := range ordered {
		nVersions += len(b.Versions)
		slots += b.Slots
	}
	manifest := map[string]any{
		"build_id": buildID, "built_at": start.UTC().Format(time.RFC3339), "dump": o.dump,
		"dump_date": dumpDate(textsPath), "langs": o.langs, "exclude_license": o.excludeLicense,
		"books": len(ordered), "versions": nVersions, "slots": slots, "format": 1,
		"default_version_policy": "among versions with >= 50% of the best coverage: highest priority, then isPrimary, then most filled segments, then title",
	}
	check(writeJSON(filepath.Join(dir, "manifest.json"), manifest))
	rep.Stats = manifest
	rep.Stats["seconds"] = int(time.Since(start).Seconds())
	check(rep.write(dir))
	step("corpus: " + dir)
	return dir
}

func attachShapes(n *catalog.Node, shapes map[*catalog.Node]*catalog.Shape) {
	n.Shape = shapes[n]
	for _, c := range n.Children {
		attachShapes(c, shapes)
	}
}

func writeText(dir, textsPath string, books []*catalog.Book, byBook map[*catalog.Book][]*versionInfo, rep *report) error {
	src, err := os.Open(textsPath)
	if err != nil {
		return err
	}
	defer src.Close()
	out, err := corpus.NewWriter(dir)
	if err != nil {
		return err
	}
	nextID := 0
	for _, b := range books {
		vs := byBook[b]
		slices.SortStableFunc(vs, func(x, y *versionInfo) int { // defaults first
			return -cmp.Compare(btoi(x.v.Default), btoi(y.v.Default))
		})
		for _, vi := range vs {
			doc, err := readDocAt(src, vi.docOff)
			if err != nil {
				return err
			}
			lines := make([]string, b.Slots)
			w := &walker{rep: newReport(), book: b.Title, shapes: map[*catalog.Node]*catalog.Shape{}} // issues were counted in pass 1
			w.emit = func(n *catalog.Node, path []int, text string) {
				s, _, err := n.Shape.Range(path)
				if err != nil {
					rep.add("segment_outside_layout", b.Title)
					return
				}
				lines[n.SlotStart+s] = text
			}
			w.node(b.Root, doc.Lookup("chapter"))
			if vi.v.Default {
				for _, line := range lines {
					rep.countTags(line)
				}
			}
			vi.v.ID = nextID
			nextID++
			out.Add(vi.v, lines)
			b.Versions = append(b.Versions, vi.v)
		}
	}
	return out.Close()
}

func convertAltStructs(c *catalog.Catalog, raw map[string][]rawAltStruct, terms map[string]term, rep *report) {
	for _, b := range c.Books {
		for _, st := range raw[b.Title] {
			if b.AltStructs == nil {
				b.AltStructs = map[string][]*catalog.AltNode{}
			}
			b.AltStructs[st.name] = convertAltNodes(c, b, st.nodes, terms, rep)
		}
	}
}

func convertAltNodes(c *catalog.Catalog, b *catalog.Book, nodes []rawNode, terms map[string]term, rep *report) []*catalog.AltNode {
	var out []*catalog.AltNode
	for _, r := range nodes {
		n := &catalog.AltNode{En: primary(r.Titles, "en"), He: primary(r.Titles, "he")}
		if t, ok := terms[r.SharedTitle]; ok {
			n.En, n.He = cmp.Or(n.En, t.en), cmp.Or(n.He, t.he)
		}
		n.En = cmp.Or(n.En, r.Key)
		canon := func(s string) string {
			if strings.TrimSpace(s) == "" { // Sefaria uses "" for unmapped entries
				return ""
			}
			rf, err := ref.Parse(c, s)
			if err != nil {
				rep.add("alt_struct_bad_ref", b.Title+": "+s)
				return ""
			}
			return rf.URL()
		}
		if r.WholeRef != "" {
			n.Ref = canon(r.WholeRef)
		}
		for _, s := range toStrings(r.Refs) {
			n.Refs = append(n.Refs, canon(s))
		}
		n.Children = convertAltNodes(c, b, r.Nodes, terms, rep)
		out = append(out, n)
	}
	return out
}

func str(doc bson.Raw, key string) string {
	s, _ := doc.Lookup(key).StringValueOK()
	return s
}

func set(csv string) map[string]bool {
	m := map[string]bool{}
	for _, s := range strings.Split(csv, ",") {
		if s = strings.TrimSpace(s); s != "" {
			m[s] = true
		}
	}
	return m
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func dumpDate(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "unknown"
	}
	return st.ModTime().UTC().Format("2006-01-02")
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
