// The calendar step (formerly sefaria-calendar): the dump's learning schedules
// as calendar.json (docs/SERVER_SPEC.md §6.7).
package main

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"sefaria/internal/calendar"
	"sefaria/internal/catalog"
	"sefaria/internal/hebrew"
	"sefaria/internal/ref"
)

// source describes one collection. Order here is the order of /v1/calendar.
type source struct {
	coll  string
	id    string
	title calendar.Text
	kind  string
}

var sources = []source{
	{"parshiot", "parashat_hashavua", calendar.Text{En: "Parashat HaShavua", He: "פרשת השבוע"}, calendar.WeekAhead},
	{"dafyomi", "daf_yomi", calendar.Text{En: "Daf Yomi", He: "דף יומי"}, calendar.Daily},
	{"daily_mishnayot", "mishnah_yomit", calendar.Text{En: "Daily Mishnah", He: "משנה יומית"}, calendar.Daily},
	{"daily_rambam", "rambam_1", calendar.Text{En: "Daily Rambam", He: `הרמב"ם היומי`}, calendar.Daily},
	{"daily_rambam_three", "rambam_3", calendar.Text{En: "Daily Rambam (3 Chapters)", He: `הרמב"ם היומי (3 פרקים)`}, calendar.Daily},
	{"halakhah_yomit", "halakhah_yomit", calendar.Text{En: "Halakhah Yomit", He: "הלכה יומית"}, calendar.Daily},
	{"arukh_hashulchan", "arukh_hashulchan", calendar.Text{En: "Arukh HaShulchan Yomi", He: "ערוך השולחן היומי"}, calendar.Daily},
	{"tanakh_yomi", "tanakh_yomi", calendar.Text{En: "Tanakh Yomi", He: `תנ"ך יומי`}, calendar.Daily},
	{"yerushalmi_yomi", "yerushalmi_yomi", calendar.Text{En: "Yerushalmi Yomi", He: "ירושלמי יומי"}, calendar.Daily},
	{"tanya_yomi", "tanya_yomi", calendar.Text{En: "Tanya Yomi", He: "תניא יומי"}, calendar.Daily},
	{"daily_tikkunei_zohar", "tikkunei_zohar", calendar.Text{En: "Tikkunei Zohar", He: "תיקוני זוהר"}, calendar.Daily},
	{"daf_weekly", "daf_a_week", calendar.Text{En: "Daf a Week", He: "דף השבוע"}, calendar.WeekBehind},
}

// buildCalendar reads the dump's learning-schedule collections, resolves their
// refs against the build in dir and writes <dir>/calendar.json (§6.7).
func buildCalendar(dump, dir string) error {
	c, err := catalog.Load(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return err
	}
	terms, err := loadCalendarTerms(filepath.Join(dump, "term.bson"))
	if err != nil {
		return err
	}
	dafAlts, err := loadDafAlts(filepath.Join(dump, "index.bson"))
	if err != nil {
		return err
	}
	b := &calBuilder{c: c, terms: terms, dafAlts: dafAlts, failed: map[string]int{}}
	f := &calendar.File{BuildID: c.BuildID}
	for _, src := range sources {
		s := &calendar.Schedule{ID: src.id, Title: src.title, Kind: src.kind}
		err := eachRaw(filepath.Join(dump, src.coll+".bson"), func(doc bson.Raw) error {
			if e, ok := b.entry(src.coll, doc); ok {
				s.Entries = append(s.Entries, e)
			}
			return nil
		})
		if err != nil {
			return err
		}
		slices.SortStableFunc(s.Entries, func(a, b calendar.Entry) int { return cmp.Compare(a.Date, b.Date) })
		s.Entries = dedupe(s.Entries)
		if len(s.Entries) > 0 {
			log.Printf("calendar %-22s %5d entries  %s … %s", src.id, len(s.Entries), s.Entries[0].Date, s.Entries[len(s.Entries)-1].Date)
		}
		f.Schedules = append(f.Schedules, s)
	}
	for r, n := range b.failed {
		log.Printf("calendar: unresolved ref ×%d: %s", n, r)
	}
	return calendar.Save(filepath.Join(dir, "calendar.json"), f)
}

type calBuilder struct {
	c       *catalog.Catalog
	dafAlts map[string]dafAlt        // "Shekalim" → Jerusalem Talmud Shekalim's "Daf Yomi" struct
	terms   map[string]calendar.Text // by lower-cased name and English titles
	failed  map[string]int
}

func (b *calBuilder) entry(coll string, doc bson.Raw) (calendar.Entry, bool) {
	var e calendar.Entry
	date, ok := docDate(doc.Lookup("date"))
	if !ok {
		b.failed["(no date) in "+coll]++
		return e, false
	}
	e.Date = date
	disp := calendar.Text{En: str(doc, "displayValue"), He: str(doc, "heDisplayValue")}
	switch coll {
	case "parshiot":
		d, _ := doc.Lookup("diaspora").BooleanOK()
		e.Diaspora = &d
		name := str(doc, "parasha")
		disp = calendar.Text{En: name, He: b.parashaHe(name)}
		e.Refs = b.refs(str(doc, "ref"))
		e.Aliyot = b.refs(strs(doc.Lookup("aliyot"))...)
		if h, ok := doc.Lookup("haftara").DocumentOK(); ok {
			els, _ := h.Elements()
			for _, el := range els {
				if rs := b.refs(strs(el.Value())...); len(rs) > 0 {
					if e.Haftarot == nil {
						e.Haftarot = map[string][]calendar.Ref{}
					}
					e.Haftarot[el.Key()] = rs
				}
			}
		}
		if n := str(doc, "shabbat_name"); n != "" {
			e.Note = &calendar.Text{En: n, He: shabbatHe(n)}
		}
	case "dafyomi", "daf_weekly":
		daf := str(doc, "daf") // "Berakhot 2": the whole daf
		if e.Refs = b.daf(daf); len(e.Refs) > 0 && !strings.Contains(daf, ":") {
			// "Bekhorot 24", in the library's spelling; Shekalim keeps its own name.
			sp := strings.LastIndexByte(daf, ' ')
			en, he := daf[:sp], strings.TrimPrefix(b.c.BookByTitle(e.Refs[0].Book).He, "תלמוד ירושלמי ")
			if bk := b.c.BookByTitle(en); bk != nil {
				en, he = bk.Title, bk.He
			}
			n, _ := strconv.Atoi(daf[sp+1:])
			disp = calendar.Text{En: en + " " + daf[sp+1:], He: he + " " + hebrew.Gematria(n)}
		}
	case "daily_rambam_three", "arukh_hashulchan":
		e.Refs = b.refs(strs(doc.Lookup("refs"))...)
	default:
		e.Refs = b.refs(str(doc, "ref"))
	}
	if len(e.Refs) == 0 {
		return e, false
	}
	if disp.En == "" {
		disp = calendar.Text{En: e.Refs[0].Human, He: e.Refs[0].He}
		if len(e.Refs) > 1 {
			last := e.Refs[len(e.Refs)-1]
			disp.En += ", " + strings.TrimPrefix(last.Human, last.Book+", ")
			disp.He += ", " + last.He
		}
	}
	e.Display = disp
	return e, true
}

// refs resolves Sefaria refs; ones that don't resolve are counted and dropped.
func (b *calBuilder) refs(in ...string) []calendar.Ref {
	var out []calendar.Ref
	for _, s := range in {
		r, err := b.resolve(s)
		if err != nil {
			if os.Getenv("DEBUG") != "" {
				log.Printf("%q: %v", s, err)
			}
			b.failed[s]++
			continue
		}
		out = append(out, calRef(r))
	}
	return out
}

func calRef(r ref.Ref) calendar.Ref {
	return calendar.Ref{Ref: r.URL(), Human: r.Human(), He: r.Hebrew(), Book: r.Book.Title}
}

func parse(c *catalog.Catalog, s string) (ref.Ref, int, int, error) {
	r, err := ref.Parse(c, s)
	if err != nil {
		return r, 0, 0, err
	}
	start, end, err := r.Slots()
	return r, start, end, err
}

// resolve parses a ref. A range that runs past the text (the schedules were
// made against older editions) is cut back: each end that doesn't exist is
// widened to its section, or its section's section.
func (b *calBuilder) resolve(s string) (ref.Ref, error) {
	r, _, _, err := parse(b.c, s)
	if err == nil || !errors.Is(err, catalog.ErrOutOfRange) {
		return r, err
	}
	dash := strings.LastIndexByte(s, '-')
	sp := strings.LastIndexByte(s, ' ')
	if dash < sp {
		return r, err
	}
	from := s[:dash]
	// "Peah 1:5:1-8" ends at "1:5:8"; "Shabbat 16:1:9-5:21" at "16:5:21".
	fromAddr := strings.Split(s[sp+1:dash], ":")
	toAddr := strings.Split(s[dash+1:], ":")
	if len(toAddr) > len(fromAddr) {
		return r, err
	}
	to := s[:sp+1] + strings.Join(append(fromAddr[:len(fromAddr)-len(toAddr):len(fromAddr)-len(toAddr)], toAddr...), ":")
	bk, start, ok := b.widen(from, true)
	if !ok {
		return r, err
	}
	bk2, end, ok := b.widen(to, false)
	if !ok || bk2 != bk || end <= start {
		return r, err
	}
	return ref.FromSlots(bk, start, end), nil
}

// widen resolves s, dropping trailing address parts until it exists, and
// returns its first (or, with first false, its end) slot.
func (b *calBuilder) widen(s string, first bool) (*catalog.Book, int, bool) {
	sp := strings.LastIndexByte(s, ' ')
	for {
		if r, start, end, err := parse(b.c, s); err == nil {
			return r.Book, map[bool]int{true: start, false: end}[first], true
		}
		i := strings.LastIndexByte(s, ':')
		if i <= sp {
			return nil, 0, false
		}
		s = s[:i]
	}
}

// daf resolves a Daf Yomi entry ("Berakhot 2"): both amudim, only amud a on
// a tractate's last daf (only amud b on a first one, Tamid 25), or the "Daf Yomi" alt structure (Shekalim is learnt
// in the Jerusalem Talmud).
func (b *calBuilder) daf(s string) []calendar.Ref {
	sp := strings.LastIndexByte(s, ' ')
	n, err := strconv.Atoi(s[sp+1:])
	if err != nil { // some days carry an ordinary ref ("Mishnah Middot 1:1-2:2")
		return b.refs(s)
	}
	title := s[:sp]
	tries := []string{fmt.Sprintf("%s %da-%db", title, n, n), fmt.Sprintf("%s %da", title, n), fmt.Sprintf("%s %db", title, n)}
	for _, try := range tries {
		if r, _, _, err := parse(b.c, try); err == nil {
			return []calendar.Ref{calRef(r)}
		}
	}
	if alt, ok := b.dafAlts[title]; ok {
		k := 2*(n-1) - alt.start // amud index of "Na" from the struct's first amud
		if k >= 0 && k < len(alt.refs) {
			first, _, _, err1 := parse(b.c, alt.refs[k])
			last := first
			var err2 error
			if k+1 < len(alt.refs) {
				last, _, _, err2 = parse(b.c, alt.refs[k+1])
			}
			if err1 == nil && err2 == nil {
				start, _, _ := first.Slots()
				_, end, _ := last.Slots()
				return []calendar.Ref{calRef(ref.FromSlots(first.Book, start, end))}
			}
		}
	}
	return b.refs(s) // not a daf ("Mishnah Kinnim 1")
}

// parashaHe names a parasha or holiday reading in Hebrew from the term
// collection; joined parshiot ("Behar-Bechukotai") are named half by half.
func (b *calBuilder) parashaHe(name string) string {
	if t, ok := b.terms[strings.ToLower(name)]; ok {
		return t.He
	}
	if t, ok := b.terms[strings.ToLower(strings.ReplaceAll(name, "-", " "))]; ok {
		return t.He
	}
	parts := strings.Split(name, "-")
	for i, p := range parts {
		t, ok := b.terms[strings.ToLower(p)]
		if !ok {
			return name
		}
		parts[i] = t.He
	}
	return strings.Join(parts, "-")
}

var shabbatNames = map[string]string{
	"Shabbat Shuva": "שבת שובה", "Shabbat Shekalim": "שבת שקלים", "Shabbat Zachor": "שבת זכור",
	"Shabbat Parah": "שבת פרה", "Shabbat HaChodesh": "שבת החודש", "Shabbat HaGadol": "שבת הגדול",
	"Shabbat Rosh Chodesh": "שבת ראש חודש", "Shabbat Machar Chodesh": "שבת מחר חודש",
	"Shabbat Rosh Chodesh Chanukah": "שבת ראש חודש חנוכה", "Shabbat Chazon": "שבת חזון",
	"Shabbat Nachamu": "שבת נחמו", "Pinchas occurring after 17 Tammuz": "פנחס אחרי י״ז בתמוז",
}

var chanukahDay = regexp.MustCompile(`^Shabbat Chanukah( II)? - Day (\d)$`)

func shabbatHe(n string) string {
	if he, ok := shabbatNames[n]; ok {
		return he
	}
	if base, ok := strings.CutSuffix(n, " (on Rosh Chodesh)"); ok && shabbatNames[base] != "" {
		return shabbatNames[base] + " (בראש חודש)"
	}
	if m := chanukahDay.FindStringSubmatch(n); m != nil {
		d, _ := strconv.Atoi(m[2])
		return "שבת חנוכה - יום " + hebrew.Gematria(d)
	}
	return n
}

// dedupe merges entries of the same date (and diaspora flag) into the first.
func dedupe(es []calendar.Entry) []calendar.Entry {
	var out []calendar.Entry
	for _, e := range es {
		if n := len(out); n > 0 && out[n-1].Date == e.Date && sameFlag(out[n-1].Diaspora, e.Diaspora) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func sameFlag(a, b *bool) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// docDate reads a BSON date (rounded to the nearest UTC day, since some were
// stored at a local midnight) or a "M/D/YYYY" string.
func docDate(v bson.RawValue) (string, bool) {
	if t, ok := v.TimeOK(); ok {
		return t.UTC().Add(12 * time.Hour).Format(time.DateOnly), true
	}
	if s, ok := v.StringValueOK(); ok {
		if t, err := time.Parse("1/2/2006", s); err == nil {
			return t.Format(time.DateOnly), true
		}
	}
	return "", false
}

// strs reads a string or an array of strings.
func strs(v bson.RawValue) []string {
	if s, ok := v.StringValueOK(); ok {
		return []string{s}
	}
	arr, ok := v.ArrayOK()
	if !ok {
		return nil
	}
	vals, _ := arr.Values()
	var out []string
	for _, x := range vals {
		if s, ok := x.StringValueOK(); ok {
			out = append(out, s)
		}
	}
	return out
}

type dafAlt struct {
	start int // amud index of refs[0] (0 = 1a)
	refs  []string
}

// loadDafAlts reads the "Daf Yomi" alt structures (one ref per amud), keyed by
// the title the Daf Yomi schedule uses (the book title without "Jerusalem Talmud ").
func loadDafAlts(path string) (map[string]dafAlt, error) {
	out := map[string]dafAlt{}
	err := eachRaw(path, func(doc bson.Raw) error {
		v, err := doc.LookupErr("alt_structs", "Daf Yomi")
		if err != nil {
			return nil
		}
		d, _ := v.DocumentOK()
		start, err := ref.ParseLabel("Talmud", str(d, "startingAddress"))
		if err != nil {
			return nil
		}
		out[strings.TrimPrefix(str(doc, "title"), "Jerusalem Talmud ")] = dafAlt{start, strs(d.Lookup("refs"))}
		return nil
	})
	return out, err
}

func loadCalendarTerms(path string) (map[string]calendar.Text, error) {
	out := map[string]calendar.Text{}
	err := eachRaw(path, func(doc bson.Raw) error {
		var t struct {
			Name   string `bson:"name"`
			Titles []struct {
				Text    string `bson:"text"`
				Lang    string `bson:"lang"`
				Primary bool   `bson:"primary"`
			} `bson:"titles"`
		}
		if bson.Unmarshal(doc, &t) != nil {
			return nil
		}
		var txt calendar.Text
		for _, ti := range t.Titles {
			if ti.Primary && ti.Lang == "en" {
				txt.En = ti.Text
			} else if ti.Primary && ti.Lang == "he" {
				txt.He = ti.Text
			}
		}
		if txt.He == "" {
			return nil
		}
		if _, dup := out[strings.ToLower(t.Name)]; !dup {
			out[strings.ToLower(t.Name)] = txt
		}
		return nil
	})
	return out, err
}

// eachRaw streams the documents of a mongodump .bson file.
func eachRaw(path string, fn func(doc bson.Raw) error) error {
	return eachDoc(path, func(_ int64, doc bson.Raw) error { return fn(doc) })
}
