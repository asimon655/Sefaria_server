package api

import (
	"slices"
	"testing"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
)

// sectionsServer is a Server with only what completeSections reads: a siddur
// (nested schema nodes), Genesis (a parasha with its aliyot, and an unnamed
// alternate node whose children are named), and a commentary.
func sectionsServer(t *testing.T) *Server {
	t.Helper()
	node := func(en, he string, lo, hi int, ch ...*catalog.Node) *catalog.Node {
		return &catalog.Node{Key: en, En: en, He: he, SlotStart: lo, SlotEnd: hi, Children: ch,
			AddressTypes: []string{"Integer"}, Shape: &catalog.Shape{N: hi - lo}}
	}
	weekday := node("Weekday", "ימי חול", 0, 4, node("Shacharit", "תפילת שחרית", 0, 2), node("Minchah", "תפילת מנחה", 2, 4))
	weekday.Shape, weekday.AddressTypes = nil, nil
	siddur := &catalog.Book{Title: "Siddur Ashkenaz", He: "סידור אשכנז", Categories: []string{"Liturgy"},
		Root: &catalog.Node{Key: "Siddur Ashkenaz", En: "Siddur Ashkenaz", SlotEnd: 6, Children: []*catalog.Node{
			weekday,
			node("Shabbat Minchah", "מנחה של שבת", 4, 6),
			node("Empty", "ריק", 6, 6), // no text: not offered
		}}}
	refs := []string{"Genesis.1.1-5", "Genesis.1.6-8", "Genesis.1.9-13", "Genesis.1.14-19", "Genesis.1.20-23", "Genesis.1.24-31", "Genesis.2.1-3"}
	gen := &catalog.Book{Title: "Genesis", He: "בראשית", Categories: []string{"Tanakh"},
		Root: &catalog.Node{Key: "Genesis", En: "Genesis", AddressTypes: []string{"Perek", "Pasuk"}, SlotEnd: 9,
			Shape: &catalog.Shape{Sub: []*catalog.Shape{{N: 9}}}},
		AltStructs: map[string][]*catalog.AltNode{
			"Parasha": {{En: "Bereshit", He: "בראשית", Ref: "Genesis.1.1-2.3", Refs: refs}},
			"Topic":   {{Children: []*catalog.AltNode{{En: "Light", He: "אור", Ref: "Genesis.1.3"}}}},
		}}
	com := &catalog.Book{Title: "Notes on Siddur", He: "הערות על הסידור", Dependence: "Commentary", Categories: []string{"Liturgy"},
		Root: &catalog.Node{Key: "Notes on Siddur", En: "Notes on Siddur", SlotEnd: 2, Children: []*catalog.Node{
			node("Minchah", "תפילת מנחה", 0, 2),
		}}}
	c := &catalog.Catalog{Books: []*catalog.Book{siddur, gen, com}}
	link(c)
	es := sectionEntries(c)
	return &Server{c: &corpus.Corpus{Catalog: c}, sections: es, sectionIx: newSectionIndex(es)}
}

func TestCompleteSections(t *testing.T) {
	s := sectionsServer(t)
	refs := func(q string) []string {
		var out []string
		for _, c := range s.completeSections(q, 20) {
			if c.Kind != "section" {
				t.Errorf("%s: kind %q", q, c.Kind)
			}
			out = append(out, c.Ref)
		}
		return out
	}
	for q, want := range map[string][]string{
		// the shortest name first; texts before commentaries on a tie
		"מנחה": {"Siddur_Ashkenaz,_Weekday,_Minchah", "Notes_on_Siddur,_Minchah", "Siddur_Ashkenaz,_Shabbat_Minchah"},
		// words from the book's name narrow it to that book
		"סידור אשכנז מנחה": {"Siddur_Ashkenaz,_Weekday,_Minchah", "Siddur_Ashkenaz,_Shabbat_Minchah"},
		"weekday min":      {"Siddur_Ashkenaz,_Weekday,_Minchah"},
		// an aliyah by its parasha's name (or the book's)
		"בראשית ראשון":     {"Genesis.1.1-5"},
		"bereshit shlishi": {"Genesis.1.9-13"},
		// the book's name alone is a book, not each of its sections
		"Siddur Ashkenaz": nil,
		// a node with no text, and an unnamed alternate node, are not offered; its child is
		"ריק":  nil,
		"אור":  {"Genesis.1.3"},
		"פרשת": {"Genesis.1.1-2.3"},
	} {
		if got := refs(q); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
	for _, c := range s.completeSections("בראשית ראשון", 1) {
		if c.He != "בראשית - פרשת בראשית - ראשון" || c.Title != "Genesis - Parashat Bereshit - Rishon" || c.Book != "Genesis" {
			t.Errorf("aliyah names: %+v", c)
		}
	}
	if got := s.completeSections("ימי חול מנחה", 5); len(got) != 1 || got[0].He != "סידור אשכנז - ימי חול - תפילת מנחה" {
		t.Errorf("path names: %+v", got)
	}
}

// One book's many matches don't fill the list while other books have some.
func TestCompleteSectionsPerBook(t *testing.T) {
	var ch []*catalog.Node
	for i, en := range []string{"Minchah 1", "Minchah 2", "Minchah 3", "Minchah 4", "Minchah 5"} {
		ch = append(ch, &catalog.Node{Key: en, En: en, SlotStart: i, SlotEnd: i + 1, AddressTypes: []string{"Integer"}, Shape: &catalog.Shape{N: 1}})
	}
	many := &catalog.Book{Title: "Many", Root: &catalog.Node{Key: "Many", En: "Many", SlotEnd: 5, Children: ch}}
	other := &catalog.Book{Title: "Other", Root: &catalog.Node{Key: "Other", En: "Other", SlotEnd: 1, Children: []*catalog.Node{
		{Key: "Minchah Long Name", En: "Minchah Long Name", SlotEnd: 1, AddressTypes: []string{"Integer"}, Shape: &catalog.Shape{N: 1}},
	}}}
	c := &catalog.Catalog{Books: []*catalog.Book{many, other}}
	link(c)
	es := sectionEntries(c)
	s := &Server{c: &corpus.Corpus{Catalog: c}, sections: es, sectionIx: newSectionIndex(es)}
	var got []string
	for _, x := range s.completeSections("minchah", 5) {
		got = append(got, x.Ref)
	}
	want := []string{"Many,_Minchah_1", "Many,_Minchah_2", "Many,_Minchah_3", "Other,_Minchah_Long_Name", "Many,_Minchah_4"}
	if !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

// link finishes a catalog built by hand: each book has the slots of its schema.
func link(c *catalog.Catalog) {
	for _, b := range c.Books {
		b.Slots = b.Root.SlotEnd
	}
	c.Link()
}
