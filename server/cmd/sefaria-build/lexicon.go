package main

import (
	"bytes"
	"cmp"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
	"sefaria/internal/search"
)

// buildLexicon writes <dir>/hebrew_forms.tsv (SERVER_SPEC §6.6a) from the
// dump's word_form and lexicon_entry and the build's Hebrew vocabulary.
func buildLexicon(dump, dir string) {
	start := time.Now()
	r := search.Readings{}
	nForms := 0
	check(eachDoc(filepath.Join(dump, "word_form.bson"), func(_ int64, doc bson.Raw) error {
		f, ok := search.SingleWord(str(doc, "form"))
		if !ok {
			return nil
		}
		w := 1.0
		if refs, ok := doc.Lookup("refs").ArrayOK(); ok {
			if vs, _ := refs.Values(); len(vs) > 0 {
				w = float64(len(vs))
			}
		}
		// A document lists the same headword in several lexicons; count it once.
		seen := map[string]bool{}
		lookups, _ := doc.Lookup("lookups").ArrayOK()
		vs, _ := lookups.Values()
		for _, v := range vs {
			l, ok := v.DocumentOK()
			if !ok {
				continue
			}
			h := search.Headword(str(l, "headword"))
			if h != "" && !seen[h] {
				seen[h] = true
				r.Add(f, h, w)
			}
		}
		nForms++
		return nil
	}))
	nEntries := 0
	check(eachDoc(filepath.Join(dump, "lexicon_entry.bson"), func(_ int64, doc bson.Raw) error {
		h := search.Headword(str(doc, "headword"))
		if h == "" {
			return nil
		}
		nEntries++
		forms := []string{str(doc, "headword")}
		if alts, ok := doc.Lookup("alt_headwords").ArrayOK(); ok {
			vs, _ := alts.Values()
			for _, v := range vs {
				if s, ok := v.StringValueOK(); ok {
					forms = append(forms, s)
				}
			}
		}
		// plural_form is HTML ("(pl. <span>אַסְטֶלוֹת</span>, resp. …)"): keep its Hebrew words.
		for _, w := range strings.Fields(search.Normalize(str(doc, "plural_form"))) {
			if search.IsHebrew(w) {
				forms = append(forms, w)
			}
		}
		for _, s := range forms {
			if f, ok := search.SingleWord(s); ok {
				r.Add(f, h, 1)
			}
		}
		return nil
	}))
	log.Printf("lexicon: %d word forms, %d lexicon entries → %d readable words  %6.1fs", nForms, nEntries, len(r), time.Since(start).Seconds())

	c, err := corpus.Open(dir)
	check(err)
	vocab, cov := hebrewVocabulary(c, r)
	t := search.BuildForms(r, func(w string) bool { return vocab[w] })
	out := filepath.Join(dir, "hebrew_forms.tsv")
	f, err := os.Create(out)
	check(err)
	check(t.WriteTSV(f))
	check(f.Close())
	st, err := os.Stat(out)
	check(err)
	var withPrefix, withHeads int
	for _, e := range t.Words {
		if len(e.Prefix) > 0 {
			withPrefix++
		}
		if len(e.Heads) > 0 {
			withHeads++
		}
	}
	log.Printf("hebrew_forms.tsv: %d words (%d with prefix forms, %d with headwords), %d headwords, %.1f MB  %6.1fs",
		len(t.Words), withPrefix, withHeads, len(t.Groups), float64(st.Size())/1e6, time.Since(start).Seconds())
	log.Printf("lexicon coverage (Hebrew tokens whose word has readings): %s", cov)
}

// coverage counts Hebrew tokens, and those the readings know, per top category.
type coverage struct {
	tok, known map[string]int
}

func (c coverage) String() string {
	cats := make([]string, 0, len(c.tok))
	var tok, known int
	for k, n := range c.tok {
		cats = append(cats, k)
		tok += n
		known += c.known[k]
	}
	slices.SortFunc(cats, func(a, b string) int { return cmp.Compare(c.tok[b], c.tok[a]) })
	var b strings.Builder
	fmt.Fprintf(&b, "all %.1f%% of %d", 100*float64(known)/float64(max(tok, 1)), tok)
	for _, k := range cats {
		fmt.Fprintf(&b, "; %s %.1f%%", k, 100*float64(c.known[k])/float64(c.tok[k]))
	}
	return b.String()
}

// hebrewVocabulary returns the normalised words of the default Hebrew versions,
// and how many of their tokens r knows, per top category.
func hebrewVocabulary(c *corpus.Corpus, r search.Readings) (map[string]bool, coverage) {
	type part struct {
		words     map[string]bool
		tok, know map[string]int
	}
	books := make(chan *catalog.Book)
	parts := make(chan part)
	var wg sync.WaitGroup
	for range runtime.NumCPU() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := part{map[string]bool{}, map[string]int{}, map[string]int{}}
			for b := range books {
				v := b.DefaultVersion("he")
				cat := "Other"
				if len(b.Categories) > 0 {
					cat = b.Categories[0]
				}
				lines := c.Lines(v, 0, b.Slots)
				for len(lines) > 0 {
					i := bytes.IndexByte(lines, '\n')
					for _, w := range strings.Fields(search.Normalize(string(lines[:i]))) {
						if !search.IsHebrew(w) {
							continue
						}
						if !p.words[w] {
							p.words[strings.Clone(w)] = true // w points into the whole normalised line
						}
						p.tok[cat]++
						if r[w] != nil {
							p.know[cat]++
						}
					}
					lines = lines[i+1:]
				}
			}
			parts <- p
		}()
	}
	go func() {
		for _, b := range c.Catalog.Books {
			if b.DefaultVersion("he") != nil {
				books <- b
			}
		}
		close(books)
		wg.Wait()
		close(parts)
	}()
	vocab := map[string]bool{}
	cov := coverage{map[string]int{}, map[string]int{}}
	for p := range parts {
		for w := range p.words {
			vocab[w] = true
		}
		for k, n := range p.tok {
			cov.tok[k] += n
			cov.known[k] += p.know[k]
		}
	}
	return vocab, cov
}
