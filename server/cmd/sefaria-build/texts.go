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

// normalize cleans a segment as stored: line breaks as <br>, and no footnotes.
func normalize(s string) string { return strings.TrimSpace(stripFootnotes(normalizer.Replace(s))) }

// Footnotes come as a marker and a body: <sup class="footnote-marker">1</sup>
// <i class="footnote">…</i>, the body possibly holding <i> of its own. The
// library doesn't show them (2026-10-14), so the build drops both. The dump
// spells the class many ways (FOOTNOTE, “footnote”, ""footnote"", a missing
// quote, endFootnote for the JPS textual notes), so a <sup> or <i> whose
// attributes mention "footnote" is a footnote, and a plain <sup> right before a
// footnote body is its marker. A body whose </i> is missing (mostly notes that
// end their segment) is dropped to the end of the segment, as the app's parser
// does; a marker without </sup>, and other malformed markup, stay.
func stripFootnotes(s string) string {
	if !strings.Contains(strings.ToLower(s), "footnote") {
		return s
	}
	var b strings.Builder
	for k := 0; k < len(s); {
		name, end, note := footnoteTag(s[k:])
		switch {
		case name == "sup":
			close := indexFold(s[k+end:], "</sup>")
			if close < 0 {
				break
			}
			after := k + end + close + len("</sup>")
			if _, _, next := footnoteTag(strings.TrimLeft(s[after:], " ")); note || next {
				k = after
				continue
			}
		case name == "i" && note:
			close := closingI(s[k+end:])
			if close < 0 { // unclosed: the rest of the segment is the note
				return b.String()
			}
			k += end + close
			continue
		}
		b.WriteByte(s[k])
		k++
	}
	return b.String()
}

// indexFold is strings.Index ignoring ASCII case, for tags like </SUP>.
func indexFold(s, sub string) int {
	for k := 0; k+len(sub) <= len(s); k++ {
		if strings.EqualFold(s[k:k+len(sub)], sub) {
			return k
		}
	}
	return -1
}

// footnoteTag reads the tag that s starts with, if it is a <sup> or an <i>:
// its name, its length, and whether its attributes mention "footnote".
func footnoteTag(s string) (name string, n int, note bool) {
	switch {
	case strings.HasPrefix(s, "<sup>") || strings.HasPrefix(s, "<sup "):
		name = "sup"
	case strings.HasPrefix(s, "<i>") || strings.HasPrefix(s, "<i "):
		name = "i"
	default:
		return "", 0, false
	}
	n = strings.IndexByte(s, '>')
	if n < 0 {
		return "", 0, false
	}
	return name, n + 1, strings.Contains(strings.ToLower(s[:n]), "footnote")
}

// closingI returns the index just past the </i> that closes an <i> opened
// before s, counting the <i> elements opened inside; -1 if there is none.
func closingI(s string) int {
	depth := 1
	for k := 0; k < len(s); k++ {
		switch {
		case strings.HasPrefix(s[k:], "</i>"):
			if depth--; depth == 0 {
				return k + len("</i>")
			}
		case strings.HasPrefix(s[k:], "<i>") || strings.HasPrefix(s[k:], "<i "):
			depth++
		}
	}
	return -1
}
