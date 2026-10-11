package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/catalog"
)

// Raw shapes of the Mongo documents we read. Unknown fields are ignored.

type rawTitle struct {
	Text    string `bson:"text"`
	Lang    string `bson:"lang"`
	Primary bool   `bson:"primary"`
}

type rawNode struct {
	NodeType     string         `bson:"nodeType"`
	Key          string         `bson:"key"`
	Default      bool           `bson:"default"`
	Titles       []rawTitle     `bson:"titles"`
	SharedTitle  string         `bson:"sharedTitle"`
	Nodes        []rawNode      `bson:"nodes"`
	AddressTypes []string       `bson:"addressTypes"`
	SectionNames []string       `bson:"sectionNames"`
	IndexOffsets map[string]any `bson:"index_offsets_by_depth"`
	WholeRef     string         `bson:"wholeRef"` // alt struct nodes
	Refs         any            `bson:"refs"`     // alt struct nodes: a list of refs, sometimes a single string
}

type rawIndex struct {
	Title           string    `bson:"title"`
	Categories      []string  `bson:"categories"`
	Schema          rawNode   `bson:"schema"`
	Order           []float64 `bson:"order"`
	Dependence      any       `bson:"dependence"`
	BaseTextTitles  []string  `bson:"base_text_titles"`
	CollectiveTitle any       `bson:"collective_title"`
	Authors         []string  `bson:"authors"`
	EnDesc          string    `bson:"enDesc"`
	HeDesc          string    `bson:"heDesc"`
	EnShortDesc     string    `bson:"enShortDesc"`
	HeShortDesc     string    `bson:"heShortDesc"`
	AltStructs      map[string]struct {
		Nodes []rawNode `bson:"nodes"`
	} `bson:"alt_structs"`
}

type rawCategory struct {
	Path        []string `bson:"path"`
	Order       float64  `bson:"order"`
	SharedTitle string   `bson:"sharedTitle"`
	EnDesc      string   `bson:"enDesc"`
	HeDesc      string   `bson:"heDesc"`
	EnShortDesc string   `bson:"enShortDesc"`
	HeShortDesc string   `bson:"heShortDesc"`
}

type term struct{ en, he string }

// Address types we know how to label (see SERVER_SPEC §3.2).
var knownAddressTypes = map[string]bool{
	"Integer": true, "Perek": true, "Pasuk": true, "Mishnah": true, "Halakhah": true,
	"Siman": true, "Seif": true, "SeifKatan": true, "Volume": true, "Section": true, "Talmud": true,
}

func loadTerms(path string) (map[string]term, error) {
	terms := map[string]term{}
	err := eachDoc(path, func(_ int64, doc bson.Raw) error {
		var t struct {
			Name   string     `bson:"name"`
			Titles []rawTitle `bson:"titles"`
		}
		if err := bson.Unmarshal(doc, &t); err != nil {
			return nil // skip odd terms
		}
		terms[t.Name] = term{primary(t.Titles, "en"), primary(t.Titles, "he")}
		return nil
	})
	return terms, err
}

func loadCategories(path string) ([]rawCategory, error) {
	var cats []rawCategory
	err := eachDoc(path, func(_ int64, doc bson.Raw) error {
		var c rawCategory
		if err := bson.Unmarshal(doc, &c); err != nil {
			return nil
		}
		cats = append(cats, c)
		return nil
	})
	return cats, err
}

func primary(titles []rawTitle, lang string) string {
	for _, t := range titles {
		if t.Primary && t.Lang == lang {
			return t.Text
		}
	}
	return ""
}

func alternates(titles []rawTitle) []string {
	var out []string
	for _, t := range titles {
		if !t.Primary {
			out = append(out, t.Text)
		}
	}
	return out
}

// loadBooks reads index.bson into catalog books (without layout or versions).
func loadBooks(path string, terms map[string]term, only map[string]bool, rep *report) ([]*catalog.Book, map[string][]rawAltStruct, error) {
	var books []*catalog.Book
	alts := map[string][]rawAltStruct{}
	err := eachDoc(path, func(_ int64, doc bson.Raw) error {
		var ix rawIndex
		if err := bson.Unmarshal(doc, &ix); err != nil {
			rep.add("index_decode_error", fmt.Sprintf("%v: %v", doc.Lookup("title"), err))
			return nil
		}
		if slices.Contains(ix.Categories, "_unlisted") || (only != nil && !only[ix.Title]) {
			return nil
		}
		root, err := convertNode(ix.Schema, terms)
		if err != nil {
			rep.add("unsupported_book", ix.Title+": "+err.Error())
			return nil
		}
		root.En = ix.Title
		b := &catalog.Book{
			Title:          ix.Title,
			He:             primary(ix.Schema.Titles, "he"),
			AltTitles:      alternates(ix.Schema.Titles),
			Categories:     ix.Categories,
			BaseTextTitles: ix.BaseTextTitles,
			Authors:        ix.Authors,
			Desc:           catalog.Text{En: ix.EnDesc, He: ix.HeDesc},
			ShortDesc:      catalog.Text{En: ix.EnShortDesc, He: ix.HeShortDesc},
			Root:           root,
		}
		for _, o := range ix.Order {
			b.Order = append(b.Order, int(o))
		}
		if s, ok := ix.Dependence.(string); ok {
			b.Dependence = s
		}
		if s, ok := ix.CollectiveTitle.(string); ok {
			b.CollectiveTitle = s
		}
		for name, st := range ix.AltStructs {
			alts[ix.Title] = append(alts[ix.Title], rawAltStruct{name, st.Nodes})
		}
		books = append(books, b)
		return nil
	})
	return books, alts, err
}

type rawAltStruct struct {
	name  string
	nodes []rawNode
}

func convertNode(r rawNode, terms map[string]term) (*catalog.Node, error) {
	n := &catalog.Node{
		Key:       r.Key,
		Default:   r.Default,
		En:        primary(r.Titles, "en"),
		He:        primary(r.Titles, "he"),
		AltTitles: alternates(r.Titles),
	}
	if t, ok := terms[r.SharedTitle]; ok && r.SharedTitle != "" {
		if n.En == "" {
			n.En = t.en
		}
		if n.He == "" {
			n.He = t.he
		}
	}
	if n.En == "" && !n.Default {
		n.En = r.Key
	}
	switch {
	case len(r.Nodes) > 0:
		for _, c := range r.Nodes {
			cn, err := convertNode(c, terms)
			if err != nil {
				return nil, err
			}
			n.Children = append(n.Children, cn)
		}
	case r.NodeType == "JaggedArrayNode":
		for _, a := range r.AddressTypes {
			if !knownAddressTypes[a] {
				return nil, fmt.Errorf("unknown address type %q", a)
			}
		}
		if len(r.AddressTypes) == 0 {
			return nil, fmt.Errorf("jagged node %q without address types", r.Key)
		}
		n.AddressTypes = r.AddressTypes
		n.SectionNames = r.SectionNames
		n.Offsets = convertOffsets(r.IndexOffsets)
	default:
		return nil, fmt.Errorf("unsupported node type %q (key %q)", r.NodeType, r.Key)
	}
	return n, nil
}

// convertOffsets reads index_offsets_by_depth: {"1": n} offsets the top level,
// {"2": [n0, n1, ...]} offsets the second level per top-level section. Deeper
// levels do not occur in the library.
func convertOffsets(m map[string]any) *catalog.Offsets {
	if len(m) == 0 {
		return nil
	}
	num := func(v any) int {
		switch x := v.(type) {
		case int32:
			return int(x)
		case int64:
			return int(x)
		case float64:
			return int(x)
		}
		return 0
	}
	o := &catalog.Offsets{Top: num(m["1"])}
	if a, ok := m["2"].(bson.A); ok {
		for _, v := range a {
			o.Sub = append(o.Sub, num(v))
		}
	}
	if o.Top == 0 && o.Sub == nil {
		return nil
	}
	return o
}

// toStrings converts a decoded BSON value that is a string or an array of strings.
func toStrings(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case bson.A:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// loadAuthorNames reads the en/he names of the given author slugs from topics.bson.
func loadAuthorNames(path string, slugs map[string]bool) (map[string]catalog.Text, error) {
	names := map[string]catalog.Text{}
	err := eachDoc(path, func(_ int64, doc bson.Raw) error {
		slug, _ := doc.Lookup("slug").StringValueOK()
		if !slugs[slug] {
			return nil
		}
		var t struct {
			Titles []rawTitle `bson:"titles"`
		}
		if err := bson.Unmarshal(doc, &t); err != nil {
			return nil
		}
		names[slug] = catalog.Text{En: primary(t.Titles, "en"), He: primary(t.Titles, "he")}
		return nil
	})
	return names, err
}

// nameBooks fills the Hebrew category names (as the TOC names them) and the author
// names shown on book pages.
func nameBooks(books []*catalog.Book, cats []rawCategory, terms map[string]term, authors map[string]catalog.Text) {
	catHe := map[string]string{} // category path -> Hebrew name
	for _, c := range cats {
		if len(c.Path) > 0 {
			catHe[strings.Join(c.Path, "/")] = cmp.Or(terms[c.SharedTitle].he, terms[c.Path[len(c.Path)-1]].he)
		}
	}
	for _, b := range books {
		b.HeCategories = make([]string, len(b.Categories))
		for i, c := range b.Categories {
			b.HeCategories[i] = cmp.Or(catHe[strings.Join(b.Categories[:i+1], "/")], terms[c].he, c)
		}
		b.AuthorNames = nil
		for _, a := range b.Authors {
			n := authors[a]
			b.AuthorNames = append(b.AuthorNames, catalog.Text{En: cmp.Or(n.En, a), He: cmp.Or(n.He, n.En, a)})
		}
	}
}
