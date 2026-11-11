// Package catalog is the in-memory model of a corpus build: books, their
// schema trees with slot layouts, and their text versions. It is written by
// the builder and read by the server as a single catalog.json file.
package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"sefaria/internal/assert"
	"sefaria/internal/hebrew"
)

type Catalog struct {
	BuildID   string   `json:"build_id"`
	Books     []*Book  `json:"books"`
	LinkTypes []string `json:"link_types,omitempty"` // indexed by links.Rec.Type

	byTitle map[string]*Book // normalized title (primary and alternate, en and he) -> book
}

type Book struct {
	Title           string                `json:"title"`
	He              string                `json:"he"`
	AltTitles       []string              `json:"alt_titles,omitempty"`
	Categories      []string              `json:"categories"`
	HeCategories    []string              `json:"he_categories,omitempty"` // same order; English where no Hebrew name exists
	Order           []int                 `json:"order,omitempty"`
	Dependence      string                `json:"dependence,omitempty"`
	BaseTextTitles  []string              `json:"base_text_titles,omitempty"`
	CollectiveTitle string                `json:"collective_title,omitempty"`
	Authors         []string              `json:"authors,omitempty"`      // topic slugs
	AuthorNames     []Text                `json:"author_names,omitempty"` // same order
	Desc            Text                  `json:"desc"`
	ShortDesc       Text                  `json:"short_desc"`
	Root            *Node                 `json:"schema"`
	AltStructs      map[string][]*AltNode `json:"alt_structs,omitempty"`
	Slots           int                   `json:"slots"`
	Versions        []*Version            `json:"versions"`

	// This book's records in links.bin (see package links).
	LinksOff  int `json:"links_off,omitempty"`
	LinksN    int `json:"links_n,omitempty"`
	LinksSpan int `json:"links_span,omitempty"`
}

type Text struct {
	En string `json:"en,omitempty"`
	He string `json:"he,omitempty"`
}

// Node is a schema node. Complex nodes have Children; jagged-array nodes
// have AddressTypes and a Shape. Default nodes have no name in refs.
type Node struct {
	Key          string   `json:"key"`
	En           string   `json:"en,omitempty"`
	He           string   `json:"he,omitempty"`
	AltTitles    []string `json:"alt_titles,omitempty"`
	Default      bool     `json:"default,omitempty"`
	Children     []*Node  `json:"children,omitempty"`
	AddressTypes []string `json:"address_types,omitempty"`
	SectionNames []string `json:"section_names,omitempty"`
	Shape        *Shape   `json:"shape,omitempty"`
	Offsets      *Offsets `json:"offsets,omitempty"`
	SlotStart    int      `json:"slot_start"`
	SlotEnd      int      `json:"slot_end"`

	Parent  *Node            `json:"-"`
	Book    *Book            `json:"-"`
	byTitle map[string]*Node // normalized child title -> child
}

func (n *Node) IsJagged() bool { return n.Children == nil }

// Offsets shift section numbering (Sefaria's index_offsets_by_depth), for books
// such as the Zohar whose paragraphs are numbered continuously across chapters:
// index i at level 0 is labeled i+1+Top, and index i at level 1 inside top-level
// section t is labeled i+1+Sub[t].
type Offsets struct {
	Top int   `json:"top,omitempty"`
	Sub []int `json:"sub,omitempty"`
}

// Offset is the numbering offset of level (0-based) given the indices of the
// levels above it.
func (n *Node) Offset(level int, above []int) int {
	o := n.Offsets
	if o == nil {
		return 0
	}
	switch level {
	case 0:
		return o.Top
	case 1:
		if len(above) > 0 && above[0] >= 0 && above[0] < len(o.Sub) {
			return o.Sub[above[0]]
		}
	}
	return 0
}

// DefaultChild returns the unnamed child of a complex node, if any.
func (n *Node) DefaultChild() *Node {
	for _, c := range n.Children {
		if c.Default {
			return c
		}
	}
	return nil
}

func (n *Node) Child(title string) *Node { return n.byTitle[hebrew.NormalizeTitle(title)] }

// Path returns the named nodes from the book root (exclusive) down to n.
func (n *Node) Path() []*Node {
	var p []*Node
	for x := n; x != nil && x.Parent != nil; x = x.Parent {
		if !x.Default {
			p = append([]*Node{x}, p...)
		}
	}
	return p
}

// AltNode is an entry of an alternate structure (for example a parasha).
type AltNode struct {
	En       string     `json:"en"`
	He       string     `json:"he,omitempty"`
	Ref      string     `json:"ref,omitempty"`  // canonical URL ref of the whole node
	Refs     []string   `json:"refs,omitempty"` // canonical URL refs of sub-sections (e.g. aliyot)
	Children []*AltNode `json:"children,omitempty"`
}

type Version struct {
	ID       int     `json:"id"`
	Lang     string  `json:"lang"`
	Title    string  `json:"title"`
	He       string  `json:"he,omitempty"`
	License  string  `json:"license,omitempty"`
	Source   string  `json:"source,omitempty"`
	Priority float64 `json:"priority,omitempty"`
	Default  bool    `json:"default,omitempty"`
	Filled   int     `json:"filled"` // non-empty segments
	Base     int64   `json:"base"`   // byte offset of the version's first line in text.txt
	OffIndex int64   `json:"off"`    // index (in uint32 units) of the version's first offset in offsets.bin
}

func Load(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Catalog
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.Link()
	return &c, nil
}

// Link sets parent pointers and builds the title lookup tables.
// Call it after building or loading a catalog.
func (c *Catalog) Link() {
	c.byTitle = make(map[string]*Book)
	add := func(t string, b *Book) {
		k := hebrew.NormalizeTitle(t)
		if _, dup := c.byTitle[k]; !dup && k != "" {
			c.byTitle[k] = b
		}
	}
	// Primary titles first, so another book's alternate title ("Meilah" for
	// Mishnah Meilah) never shadows a primary title.
	for _, b := range c.Books {
		add(b.Title, b)
		add(b.He, b)
		linkNode(b.Root, nil, b)
		assert.That(b.Root.SlotStart == 0 && b.Root.SlotEnd == b.Slots, "%s: its schema covers slots [%d, %d), the book has %d", b.Title, b.Root.SlotStart, b.Root.SlotEnd, b.Slots)
		assert.That(c.byTitle[hebrew.NormalizeTitle(b.Title)] != nil, "%s: no book answers to its own title", b.Title)
	}
	for _, b := range c.Books {
		for _, t := range b.AltTitles {
			add(t, b)
			add(strings.TrimSuffix(t, "."), b) // "Ber." also matches "Ber 2a"
		}
	}
}

func linkNode(n, parent *Node, b *Book) {
	n.Parent, n.Book = parent, b
	if n.Children == nil {
		size := 0
		if n.Shape != nil {
			size = n.Shape.Finalize()
		}
		assert.That(n.SlotEnd-n.SlotStart == size, "%s, node %q: slots [%d, %d) for a shape of %d", b.Title, n.Key, n.SlotStart, n.SlotEnd, size)
		return
	}
	if assert.On {
		at := n.SlotStart
		for _, ch := range n.Children {
			assert.That(ch.SlotStart == at && ch.SlotEnd >= at, "%s, node %q: slots [%d, %d) don't follow %d", b.Title, ch.Key, ch.SlotStart, ch.SlotEnd, at)
			at = ch.SlotEnd
		}
		assert.That(at == n.SlotEnd, "%s, node %q: its children end at slot %d, it at %d", b.Title, n.Key, at, n.SlotEnd)
	}
	n.byTitle = make(map[string]*Node)
	for _, ch := range n.Children {
		linkNode(ch, n, b)
		if ch.Default {
			continue
		}
		for _, t := range append([]string{ch.Key, ch.En, ch.He}, ch.AltTitles...) {
			if k := hebrew.NormalizeTitle(t); k != "" {
				if _, dup := n.byTitle[k]; !dup {
					n.byTitle[k] = ch
				}
			}
		}
	}
}

// BookByTitle looks a book up by any of its titles.
func (c *Catalog) BookByTitle(title string) *Book { return c.byTitle[hebrew.NormalizeTitle(title)] }

// DefaultVersion returns the default version of a book for a language.
func (b *Book) DefaultVersion(lang string) *Version {
	for _, v := range b.Versions {
		if v.Lang == lang && v.Default {
			return v
		}
	}
	return nil
}

func Save(path string, c *Catalog) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
