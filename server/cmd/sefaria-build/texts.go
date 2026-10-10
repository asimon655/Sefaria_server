package main

import (
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/catalog"
)

// versionInfo is what pass 1 learns about one text version.
type versionInfo struct {
	book      *catalog.Book
	v         *catalog.Version
	isPrimary bool
	docOff    int64 // offset of the version document in texts.bson
}

// emitFunc receives every non-empty segment: its jagged node, full path, and text.
type emitFunc func(n *catalog.Node, path []int, text string)

// walker traverses a version's "chapter" value alongside the book schema.
// Pass 1 uses it to collect shapes (emit == nil); pass 2 to emit segments.
type walker struct {
	rep    *report
	book   string
	emit   emitFunc
	shapes map[*catalog.Node]*catalog.Shape
	filled int
}

func (w *walker) node(n *catalog.Node, v bson.RawValue) {
	if n.IsJagged() {
		s := w.jagged(n, v, 0, nil)
		if s != nil {
			w.shapes[n] = catalog.Merge(w.shapes[n], s)
		}
		return
	}
	doc, ok := v.DocumentOK()
	if !ok {
		w.rep.add("complex_node_not_object", w.book+": "+n.Key)
		return
	}
	elems, _ := doc.Elements()
	for _, e := range elems {
		key := e.Key()
		child := findChild(n, key)
		if child == nil {
			w.rep.add("unknown_child_key", w.book+": "+key)
			continue
		}
		w.node(child, e.Value())
	}
}

func findChild(n *catalog.Node, key string) *catalog.Node {
	for _, c := range n.Children {
		if c.Key == key {
			return c
		}
	}
	return n.Child(key)
}

// jagged returns the shape of v at the given level; nil if it holds no text.
func (w *walker) jagged(n *catalog.Node, v bson.RawValue, level int, path []int) *catalog.Shape {
	depth := len(n.AddressTypes)
	items := asArray(v)
	if level == depth-1 { // segment level
		last := -1
		for i, it := range items {
			text := w.segment(it)
			if text == "" {
				continue
			}
			last = i
			w.filled++
			if w.emit != nil {
				w.emit(n, append(path, i), text)
			}
		}
		if last < 0 {
			return nil
		}
		return &catalog.Shape{N: last + 1}
	}
	if v.Type == bson.TypeString {
		w.rep.add("too_shallow", w.book)
	}
	s := &catalog.Shape{Sub: make([]*catalog.Shape, len(items))}
	last := -1
	for i, it := range items {
		if s.Sub[i] = w.jagged(n, it, level+1, append(path, i)); s.Sub[i] != nil {
			last = i
		}
	}
	if last < 0 {
		return nil
	}
	s.Sub = s.Sub[:last+1]
	return s
}

// asArray returns the elements of an array; a lone string counts as a one-element array.
func asArray(v bson.RawValue) []bson.RawValue {
	switch v.Type {
	case bson.TypeArray:
		vals, _ := v.Array().Values()
		return vals
	case bson.TypeString:
		return []bson.RawValue{v}
	}
	return nil
}

// segment returns the normalized text of a segment value. Arrays found at the
// segment level (deeper than the schema) are joined with <br>.
func (w *walker) segment(v bson.RawValue) string {
	switch v.Type {
	case bson.TypeString:
		return normalize(v.StringValue())
	case bson.TypeArray:
		var parts []string
		for _, it := range asArray(v) {
			if t := w.segment(it); t != "" {
				parts = append(parts, t)
			}
		}
		if len(parts) > 0 {
			w.rep.add("too_deep", w.book)
		}
		return strings.Join(parts, "<br>")
	}
	return ""
}

var normalizer = strings.NewReplacer("\r", "", "\n", "<br>")

func normalize(s string) string { return strings.TrimSpace(normalizer.Replace(s)) }
