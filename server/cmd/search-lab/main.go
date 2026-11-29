// Command search-lab compares offline search strategies on a real build:
// normalisers, index layouts and query expansions, measured for disk, memory,
// speed and accuracy against the test set in
// internal/search/testdata/offline_queries.tsv.
//
//	go run ./cmd/search-lab grep -build <build> [-lang he] [-x off|all|naive] [-n 30] <query>
//	go run ./cmd/search-lab run  -build <build> [-queries file] [-out dir] [-only a,b]
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	"sefaria/internal/search"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: search-lab grep|run|check ...")
	}
	switch os.Args[1] {
	case "grep":
		grep(os.Args[2:])
	case "sizes":
		sizes(os.Args[2:])
	case "run":
		run(os.Args[2:])
	default:
		log.Fatalf("unknown command %q", os.Args[1])
	}
}

// grep prints the segments a query matches with the production normaliser
// and matcher (or, with -re, a regexp over the raw text): the tool used to
// write and check the test set by hand.
func grep(args []string) {
	fs := flag.NewFlagSet("grep", flag.ExitOnError)
	build := fs.String("build", "/home/user/data/corpus/CURRENT", "build directory")
	lang := fs.String("lang", "", "he or en (default: from the query)")
	x := fs.String("x", "", "expansion: off, all, naive, or default prefix forms")
	n := fs.Int("n", 30, "hits to print")
	re := fs.Bool("re", false, "the query is a regexp over the raw segment")
	book := fs.String("book", "", "only books whose title contains this")
	minus := fs.String("minus", "", "only hits that this expansion mode does not match")
	fs.Parse(args)
	q := strings.Join(fs.Args(), " ")
	lib, err := OpenLibrary(*build)
	check(err)
	forms := loadForms(lib.Forms, &Norm{Name: "v1"})
	l := *lang
	if l == "" {
		l = "en"
		if search.IsHebrew(q) {
			l = "he"
		}
	}
	var match func(seg string) bool
	if *re {
		rx := regexp.MustCompile(q)
		match = rx.MatchString
	} else {
		norm := &Norm{Name: "v1"}
		e := Expander{Mode: *x, Forms: forms}
		if *x == "" {
			e.Mode = "prefix"
		}
		cl := e.Expand(norm.Parse(q))
		match = func(seg string) bool { _, ok := search.Match(norm.Tokens(seg), cl); return ok }
		if *minus != "" {
			e2 := Expander{Mode: *minus, Forms: forms}
			cl2 := e2.Expand(norm.Parse(q))
			m1 := match
			match = func(seg string) bool {
				_, ok := search.Match(norm.Tokens(seg), cl2)
				return m1(seg) && !ok
			}
		}
	}
	count := 0
	for _, b := range lib.Books {
		if *book != "" && !strings.Contains(b.Title, *book) {
			continue
		}
		t := b.Texts[l]
		if t == nil {
			continue
		}
		for bi := range t.Blocks {
			for j, seg := range t.Lines(bi) {
				if seg == "" || !match(seg) {
					continue
				}
				count++
				if count <= *n {
					s := search.Snippet(seg, nil)
					if r := []rune(s); len(r) > 160 {
						s = string(r[:160]) + "…"
					}
					fmt.Printf("%-40s %s\n", t.RefURL(t.First(bi)+j), s)
				}
			}
		}
	}
	fmt.Printf("-- %d hits\n", count)
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
