package main

import (
	"cmp"
	"slices"
	"strings"

	"sefaria/internal/catalog"
)

type tocNode struct {
	Kind     string        `json:"kind"` // "category" | "book"
	Title    string        `json:"title,omitempty"`
	En       string        `json:"en,omitempty"`
	He       string        `json:"he,omitempty"`
	Desc     *catalog.Text `json:"desc,omitempty"`
	Short    *catalog.Text `json:"short,omitempty"`
	Children []*tocNode    `json:"children,omitempty"`

	order float64
	book  *catalog.Book
}

// buildTOC builds the category tree and returns it with the books in TOC order.
// Ordering: categories by their "order" field; books by their "order" field,
// then by their base text's order (commentaries follow their base text), then title.
func buildTOC(books []*catalog.Book, cats []rawCategory, terms map[string]term) ([]*tocNode, []*catalog.Book) {
	root := &tocNode{}
	byPath := map[string]*tocNode{"": root}
	var ensure func(path []string) *tocNode
	ensure = func(path []string) *tocNode {
		key := strings.Join(path, "/")
		if n, ok := byPath[key]; ok {
			return n
		}
		parent := ensure(path[:len(path)-1])
		name := path[len(path)-1]
		n := &tocNode{Kind: "category", En: name, He: terms[name].he, order: 1e9}
		parent.Children = append(parent.Children, n)
		byPath[key] = n
		return n
	}
	for _, c := range cats {
		if len(c.Path) == 0 {
			continue
		}
		n := ensure(c.Path)
		n.order = c.Order
		if t, ok := terms[c.SharedTitle]; ok && t.he != "" {
			n.He = t.he
		}
		if c.EnDesc != "" || c.HeDesc != "" {
			n.Desc = &catalog.Text{En: c.EnDesc, He: c.HeDesc}
		}
		if c.EnShortDesc != "" || c.HeShortDesc != "" {
			n.Short = &catalog.Text{En: c.EnShortDesc, He: c.HeShortDesc}
		}
	}

	byTitle := map[string]*catalog.Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}
	orderOf := func(b *catalog.Book) []int {
		if len(b.Order) > 0 {
			return b.Order
		}
		if len(b.BaseTextTitles) > 0 {
			if base, ok := byTitle[b.BaseTextTitles[0]]; ok && len(base.Order) > 0 {
				return base.Order
			}
		}
		return []int{1 << 30}
	}
	for _, b := range books {
		parent := ensure(b.Categories)
		n := &tocNode{Kind: "book", Title: b.Title, He: b.He, book: b}
		if b.ShortDesc != (catalog.Text{}) {
			n.Short = &b.ShortDesc
		}
		parent.Children = append(parent.Children, n)
	}

	var ordered []*catalog.Book
	var sortAndCollect func(n *tocNode) bool // reports whether the subtree has books
	sortAndCollect = func(n *tocNode) bool {
		slices.SortStableFunc(n.Children, func(a, b *tocNode) int {
			if a.Kind != b.Kind {
				return cmp.Compare(b.Kind, a.Kind) // categories before books
			}
			if a.Kind == "category" {
				return cmp.Or(cmp.Compare(a.order, b.order), cmp.Compare(a.En, b.En))
			}
			return cmp.Or(slices.Compare(orderOf(a.book), orderOf(b.book)), cmp.Compare(a.Title, b.Title))
		})
		kept := n.Children[:0]
		for _, c := range n.Children {
			if c.Kind == "book" {
				ordered = append(ordered, c.book)
				kept = append(kept, c)
			} else if sortAndCollect(c) {
				kept = append(kept, c)
			}
		}
		n.Children = kept
		return len(kept) > 0
	}
	sortAndCollect(root)
	return root.Children, ordered
}
