package main

import (
	"errors"
	"path/filepath"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/catalog"
	"sefaria/internal/hebrew"
	"sefaria/internal/links"
	"sefaria/internal/ref"
)

// buildLinks streams links.bson, resolves both refs of every link to slot
// intervals, and writes links.bin with each link in both directions (see
// package links). It sets the per-book link ranges and c.LinkTypes.
// Unresolved refs are counted in the report, never stored.
func buildLinks(dumpPath, indexPath, dir string, c *catalog.Catalog, rep *report) error {
	outside, err := unbuiltTitles(indexPath, c)
	if err != nil {
		return err
	}
	index := make(map[*catalog.Book]uint32, len(c.Books))
	for i, b := range c.Books {
		index[b] = uint32(i)
	}
	typeID := map[string]uint32{}
	outsideLinks := 0
	var ls []links.Link
	// resolve returns the ref's book and slots, and whether it is coarser than a segment
	resolve := func(s string) (*catalog.Book, int, int, bool, bool) {
		r, err := ref.Parse(c, s)
		if err == nil {
			var start, end int
			if start, end, err = r.Slots(); err == nil {
				coarse := !r.Node.IsJagged() || len(r.Sections) < len(r.Node.AddressTypes)
				return r.Book, start, end, coarse, true
			}
		}
		reason := "bad_ref"
		switch {
		case errors.Is(err, ref.ErrUnknownTitle) && outside.has(s):
			reason = "outside_build" // a book left out on purpose (no he/en text, dictionary)
		case errors.Is(err, ref.ErrUnknownTitle):
			reason = "unknown_title"
		case errors.Is(err, catalog.ErrOutOfRange):
			reason = "out_of_range"
		}
		rep.add("link_ref_"+reason, s)
		return nil, 0, 0, false, false
	}

	total, resolved := 0, 0
	err = eachDoc(dumpPath, func(_ int64, doc bson.Raw) error {
		total++
		arr, ok := doc.Lookup("refs").ArrayOK()
		if !ok {
			rep.Counts["link_malformed"]++
			return nil
		}
		vals, err := arr.Values()
		if err != nil || len(vals) != 2 {
			rep.Counts["link_malformed"]++
			return nil
		}
		s1, _ := vals[0].StringValueOK()
		s2, _ := vals[1].StringValueOK()
		b1, a1, e1, c1, ok1 := resolve(s1)
		b2, a2, e2, c2, ok2 := resolve(s2)
		if !ok1 || !ok2 {
			if (!ok1 && outside.has(s1)) || (!ok2 && outside.has(s2)) {
				outsideLinks++
			}
			return nil
		}
		resolved++
		t := strings.ToLower(str(doc, "type"))
		id, ok := typeID[t]
		if !ok {
			id = uint32(len(c.LinkTypes))
			typeID[t] = id
			c.LinkTypes = append(c.LinkTypes, t)
		}
		ls = append(ls, links.Link{ABook: index[b1], AStart: uint32(a1), AEnd: uint32(e1),
			BBook: index[b2], BStart: uint32(a2), BEnd: uint32(e2), Type: id, ACoarse: c1, BCoarse: c2})
		return nil
	})
	if err != nil {
		return err
	}

	out := links.Assemble(ls, c.Books)
	// a link is outside the build if either ref is; the target counts the rest
	inBuild := total - outsideLinks
	rep.Stats["links_total"] = total
	rep.Stats["links_outside_build"] = outsideLinks
	rep.Stats["links_resolved"] = resolved
	rep.Stats["links_resolved_pct"] = float64(resolved*1000/max(inBuild, 1)) / 10
	rep.Stats["link_records"] = len(out)
	return links.Write(filepath.Join(dir, "links.bin"), out)
}

// titleSet holds normalized titles of books that are in the dump's index but
// not in the build.
type titleSet map[string]bool

func (t titleSet) has(r string) bool {
	s := hebrew.NormalizeTitle(r)
	for i := len(s); i > 0; i-- {
		if i == len(s) || strings.ContainsRune(" ,.:", rune(s[i])) {
			if t[s[:i]] {
				return true
			}
		}
	}
	return false
}

func unbuiltTitles(indexPath string, c *catalog.Catalog) (titleSet, error) {
	t := titleSet{}
	err := eachDoc(indexPath, func(_ int64, doc bson.Raw) error {
		title := str(doc, "title")
		if c.BookByTitle(title) != nil {
			return nil
		}
		t[hebrew.NormalizeTitle(title)] = true
		if titles, ok := doc.Lookup("schema", "titles").ArrayOK(); ok {
			vals, _ := titles.Values()
			for _, v := range vals {
				if d, ok := v.DocumentOK(); ok {
					if s, ok := d.Lookup("text").StringValueOK(); ok {
						t[hebrew.NormalizeTitle(s)] = true
					}
				}
			}
		}
		return nil
	})
	return t, err
}
