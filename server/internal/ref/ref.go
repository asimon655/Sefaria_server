// Package ref parses and formats text references.
//
// Accepted input forms (case-insensitive, "_" equals space):
//
//	URL:    Genesis.1.1-5   Shulchan_Arukh,_Orach_Chayim.1.1   Berakhot.2a.5-3b.2
//	Human:  Genesis 1:1-5   Shulchan Arukh, Orach Chayim 1:1   Pesach Haggadah, Kadesh 2
//	Hebrew: בראשית א:א-ה    ברכות ב ע"א:ה
//
// Sections are 0-based indices internally; Talmud index 2 is daf "2a".
package ref

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
	"sefaria/internal/hebrew"
)

type Ref struct {
	Book     *catalog.Book
	Node     *catalog.Node // deepest node; jagged unless the ref is a whole complex node
	Sections []int         // 0-based; may be shorter than the node depth
	To       []int         // range end (same length as Sections), nil if not a range
}

var (
	ErrUnknownTitle = errors.New("unknown title")
	ErrBadSection   = errors.New("bad section")
	ErrTooLong      = errors.New("ref too long")
)

// MaxLen is the longest input Parse reads, in bytes. The longest ref in the
// library is under half of it; finding where a title ends tries every
// separator, so an input of a megabyte would take minutes.
const MaxLen = 512

func (r Ref) IsRange() bool { return r.To != nil }

// Slots resolves the ref to a slot range [start, end) within its book.
func (r Ref) Slots() (int, int, error) {
	n := r.Node
	if !n.IsJagged() || len(r.Sections) == 0 {
		return n.SlotStart, n.SlotEnd, nil
	}
	assert.That(len(r.Sections) <= len(n.AddressTypes) && (r.To == nil || len(r.To) == len(r.Sections)),
		"ref into %s with sections %v to %v at depth %d", r.Book.Title, r.Sections, r.To, len(n.AddressTypes))
	if n.Shape == nil {
		return 0, 0, catalog.ErrOutOfRange
	}
	s, e, err := n.Shape.Range(r.Sections)
	if err != nil {
		return 0, 0, err
	}
	if r.To != nil {
		_, e2, err := n.Shape.Range(r.To)
		if err != nil {
			return 0, 0, err
		}
		if e2 < e {
			return 0, 0, fmt.Errorf("%w: range end before start", ErrBadSection)
		}
		e = e2
	}
	return n.SlotStart + s, n.SlotStart + e, nil
}

// Parse parses a ref in any accepted form.
func Parse(c *catalog.Catalog, input string) (Ref, error) {
	if len(input) > MaxLen {
		return Ref{}, fmt.Errorf("%w: %d bytes", ErrTooLong, len(input))
	}
	s := hebrew.NormalizeTitle(input)
	book, rest := matchBook(c, s)
	if book == nil {
		return Ref{}, fmt.Errorf("%w: %q", ErrUnknownTitle, input)
	}
	r := Ref{Book: book}
	node := book.Root
	for !node.IsJagged() {
		rest = strings.TrimLeft(rest, " ,.")
		if rest == "" {
			r.Node = node
			return r, nil
		}
		child, rem := matchChild(node, rest)
		if child == nil {
			child = node.DefaultChild()
			if child == nil {
				return Ref{}, fmt.Errorf("%w: no section %q in %s", ErrUnknownTitle, rest, book.Title)
			}
			rem = rest
		}
		node, rest = child, rem
	}
	r.Node = node
	if err := parseSections(&r, strings.TrimLeft(rest, " ,.:")); err != nil {
		return Ref{}, fmt.Errorf("%q: %w", input, err)
	}
	return r, nil
}

// cut positions where a title may end: end of string or before a separator.
func titleCuts(s string) []int {
	cuts := []int{len(s)}
	for i := len(s) - 1; i > 0; i-- {
		switch s[i] {
		case ' ', ',', '.', ':':
			cuts = append(cuts, i)
		}
	}
	return cuts
}

func matchBook(c *catalog.Catalog, s string) (*catalog.Book, string) {
	for _, i := range titleCuts(s) {
		if b := c.BookByTitle(s[:i]); b != nil {
			return b, s[i:]
		}
	}
	return nil, s
}

func matchChild(n *catalog.Node, s string) (*catalog.Node, string) {
	for _, i := range titleCuts(s) {
		if ch := n.Child(s[:i]); ch != nil {
			return ch, s[i:]
		}
	}
	return nil, s
}

func parseSections(r *Ref, s string) error {
	if s == "" {
		return nil
	}
	s = strings.NewReplacer(` ע"א`, "a", ` ע"ב`, "b", `ע"א`, "a", `ע"ב`, "b", "–", "-").Replace(s)
	from, to, isRange := strings.Cut(s, "-")
	depth := len(r.Node.AddressTypes)
	fromTokens := splitSections(from)
	start, err := parseLabels(r.Node.AddressTypes, fromTokens)
	if err != nil {
		return err
	}
	unoffset(r.Node, start, 0)
	if len(start) > depth {
		return fmt.Errorf("%w: too many sections", ErrBadSection)
	}
	endTokens := splitSections(to)
	if len(start) == 0 {
		if len(endTokens) > 0 {
			return fmt.Errorf("%w: range end without a start", ErrBadSection)
		}
		return nil // only separators ("Genesis -"): the node itself
	}
	r.Sections = start
	if !isRange || len(endTokens) == 0 { // a trailing dash ("Genesis 1-") is no range
		last := len(start) - 1
		if r.Node.AddressTypes[last] == "Talmud" && !hasAmud(fromTokens[last]) {
			bareDaf(r, last)
		}
		return nil
	}
	if len(endTokens) > len(start) {
		return fmt.Errorf("%w: range end longer than start", ErrBadSection)
	}
	k := len(start) - len(endTokens) // right-aligned: Genesis 1:1-5
	end, err := parseLabels(r.Node.AddressTypes[k:], endTokens)
	if err != nil {
		return err
	}
	r.To = append(append([]int{}, start[:k]...), end...)
	unoffset(r.Node, r.To, k)
	return nil
}

// bareDaf resolves a daf given without an amud ("Nedarim 37", "נדרים לז"), whose amud a is
// r.Sections[level]: both amudim when the text has both, else the one it has.
// A tractate's last daf often ends on amud a ("Berakhot 64"), and some start
// on amud b ("Tamid 25"). With neither, the ref stays the whole daf, and
// resolving it reports that it is out of range.
func bareDaf(r *Ref, level int) {
	b := append([]int{}, r.Sections...)
	b[level]++
	has := func(path []int) bool {
		if r.Node.Shape == nil {
			return false
		}
		_, _, err := r.Node.Shape.Range(path)
		return err == nil
	}
	switch hasA, hasB := has(r.Sections), has(b); {
	case hasA && !hasB:
	case hasB && !hasA:
		r.Sections = b
	default:
		r.To = b
	}
}

// unoffset turns section labels (already 1-based numbers minus one) at levels
// from..len-1 into indices, undoing the node's numbering offsets.
func unoffset(n *catalog.Node, idx []int, from int) {
	for i := from; i < len(idx); i++ {
		idx[i] -= n.Offset(i, idx[:i])
	}
}

// Number is the displayed number of the ref's last section level (for a
// segment ref, the segment number), including numbering offsets.
func (r Ref) Number() int {
	last := len(r.Sections) - 1
	if last < 0 {
		return 0
	}
	return r.Sections[last] + 1 + r.Node.Offset(last, r.Sections[:last])
}

func splitSections(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == ':' || r == ' ' || r == ',' })
}

func parseLabels(types []string, tokens []string) ([]int, error) {
	out := make([]int, len(tokens))
	for i, t := range tokens {
		if i >= len(types) {
			return nil, fmt.Errorf("%w: too many sections", ErrBadSection)
		}
		v, err := ParseLabel(types[i], t)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// ParseLabel parses one section label ("12", "יב", "2a") to a 0-based index.
func ParseLabel(addrType, t string) (int, error) {
	if addrType == "Talmud" {
		amud := 0
		if n := len(t); n > 1 && (t[n-1] == 'a' || t[n-1] == 'b') {
			if t[n-1] == 'b' {
				amud = 1
			}
			t = t[:n-1]
		}
		d, err := parseNumber(t)
		if err != nil {
			return 0, err
		}
		return (d-1)*2 + amud, nil
	}
	n, err := parseNumber(t)
	return n - 1, err
}

func parseNumber(t string) (int, error) {
	if n, err := strconv.Atoi(t); err == nil && n > 0 {
		return n, nil
	}
	if n, ok := hebrew.ParseGematria(t); ok && n > 0 {
		return n, nil
	}
	return 0, fmt.Errorf("%w: %q", ErrBadSection, t)
}

// hasAmud reports whether a daf label names its amud ("2a", "בb" after ע"ב
// became b); without one ("37", "לז") it means the whole daf.
func hasAmud(t string) bool {
	n := len(t)
	return n > 1 && (t[n-1] == 'a' || t[n-1] == 'b')
}

// Label formats a 0-based section index ("2a", "12").
func Label(addrType string, i int) string {
	if addrType == "Talmud" {
		return strconv.Itoa(i/2+1) + string(rune('a'+i%2))
	}
	return strconv.Itoa(i + 1)
}

// HeLabel formats a 0-based section index in Hebrew ("ב ע\"א", "יב").
func HeLabel(addrType string, i int) string {
	if addrType == "Talmud" {
		return hebrew.Gematria(i/2+1) + []string{` ע"א`, ` ע"ב`}[i%2]
	}
	return hebrew.Gematria(i + 1)
}

// URL formats the canonical URL form: Shulchan_Arukh,_Orach_Chayim.1.1-5
func (r Ref) URL() string {
	return strings.ReplaceAll(r.format(false, ".", ".", Label), " ", "_")
}

// Human formats Sefaria's normal form: Shulchan Arukh, Orach Chayim 1:1-5
func (r Ref) Human() string { return r.format(false, " ", ":", Label) }

// Hebrew formats the Hebrew form: שולחן ערוך, אורח חיים א:א-ה
func (r Ref) Hebrew() string { return r.format(true, " ", ":", HeLabel) }

func (r Ref) format(he bool, first, sep string, label func(string, int) string) string {
	var b strings.Builder
	if he {
		b.WriteString(r.Book.He)
	} else {
		b.WriteString(r.Book.Title)
	}
	for _, n := range r.Node.Path() {
		b.WriteString(", ")
		if he && n.He != "" {
			b.WriteString(n.He)
		} else {
			b.WriteString(n.En)
		}
	}
	types := r.Node.AddressTypes
	// labels formats full[from:], applying numbering offsets
	labels := func(full []int, from int) string {
		parts := make([]string, len(full)-from)
		for i := from; i < len(full); i++ {
			parts[i-from] = label(types[i], full[i]+r.Node.Offset(i, full[:i]))
		}
		return strings.Join(parts, sep)
	}
	if len(r.Sections) > 0 {
		b.WriteString(first)
		b.WriteString(labels(r.Sections, 0))
	}
	if r.To != nil {
		k := 0
		for k < len(r.To)-1 && r.To[k] == r.Sections[k] {
			k++
		}
		if !equal(r.Sections, r.To) {
			b.WriteString("-")
			b.WriteString(labels(r.To, k))
		}
	}
	return b.String()
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// At returns the segment ref of a slot in a book (slot must be in [0, b.Slots)).
func At(b *catalog.Book, slot int) Ref {
	assert.That(slot >= 0 && slot < b.Slots, "slot %d of %s, which has %d", slot, b.Title, b.Slots)
	n := b.Root
	for !n.IsJagged() {
		next := n
		for _, c := range n.Children {
			if slot >= c.SlotStart && slot < c.SlotEnd {
				next = c
				break
			}
		}
		if next == n {
			return Ref{Book: b, Node: b.Root}
		}
		n = next
	}
	r := Ref{Book: b, Node: n, Sections: n.Shape.Path(slot - n.SlotStart)}
	if assert.On {
		s, e, err := r.Slots()
		assert.That(err == nil && s == slot && e == slot+1, "slot %d of %s gave %s, which is slots [%d, %d) (%v)", slot, b.Title, r.URL(), s, e, err)
	}
	return r
}

// Section returns the ref without its last level (the section a segment is in).
func (r Ref) Section() Ref {
	if len(r.Sections) > 0 {
		r.Sections = r.Sections[:len(r.Sections)-1]
	}
	r.To = nil
	return r
}

// FromSlots returns a ref for slots [start, end) of a book: a segment, a
// whole section when the interval is exactly one, or a segment range. An
// interval that crosses schema nodes is cut at the end of the first node.
func FromSlots(b *catalog.Book, start, end int) Ref {
	assert.That(start < end && end <= b.Slots, "slots [%d, %d) of %s, which has %d", start, end, b.Title, b.Slots)
	s := At(b, start)
	if end-start <= 1 {
		return s
	}
	if sec := s.Section(); len(sec.Sections) > 0 || sec.Node.IsJagged() {
		if a, e, err := sec.Slots(); err == nil && a == start && e == end {
			return sec
		}
	}
	e := At(b, end-1)
	if e.Node != s.Node {
		e = At(b, s.Node.SlotEnd-1)
	}
	s.To = e.Sections
	return s
}
