package calendar

import (
	"path/filepath"
	"testing"
	"time"
)

func day(s string) time.Time {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return t
}

func entry(date, name string, diaspora *bool) Entry {
	return Entry{Date: date, Diaspora: diaspora, Display: Text{En: name}, Refs: []Ref{{Ref: name}}}
}

func TestOn(t *testing.T) {
	yes, no := true, false
	f := &File{Schedules: []*Schedule{
		{ID: "parasha", Kind: WeekAhead, Entries: []Entry{
			entry("2026-05-16", "Bamidbar", &yes), entry("2026-05-16", "Bamidbar", &no),
			entry("2026-05-23", "Shavuot II", &yes), entry("2026-05-23", "Nasso", &no),
			entry("2026-05-30", "Nasso", &yes), entry("2026-05-30", "Beha'alotcha", &no),
		}},
		{ID: "daily", Kind: Daily, Entries: []Entry{entry("2026-05-17", "a", nil), entry("2026-05-18", "b", nil), entry("2026-05-20", "d", nil)}},
		{ID: "weekly", Kind: WeekBehind, Entries: []Entry{entry("2026-05-10", "w1", nil), entry("2026-05-17", "w2", nil)}},
	}}
	cases := []struct {
		date     string
		diaspora bool
		want     map[string]string
	}{
		{"2026-05-17", true, map[string]string{"parasha": "Shavuot II", "daily": "a", "weekly": "w2"}},
		{"2026-05-17", false, map[string]string{"parasha": "Nasso", "daily": "a", "weekly": "w2"}},
		{"2026-05-16", true, map[string]string{"parasha": "Bamidbar", "weekly": "w1"}},   // Shabbat itself; the week began on the 10th
		{"2026-05-19", false, map[string]string{"parasha": "Nasso", "weekly": "w2"}},     // no daily entry that day
		{"2026-05-23", true, map[string]string{"parasha": "Shavuot II", "weekly": "w2"}}, // 6 days into w2's week
		{"2026-05-24", true, map[string]string{"parasha": "Nasso"}},                      // w2 has lapsed, no w3 in the data
		{"2026-06-01", true, map[string]string{}},                                        // past every schedule
	}
	cal, err := f.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		got := map[string]string{}
		hits, err := cal.On(day(c.date), c.diaspora)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			got[h.Schedule.ID] = h.Entry.Display.En
		}
		if len(got) != len(c.want) {
			t.Errorf("%s diaspora=%v: got %v, want %v", c.date, c.diaspora, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s diaspora=%v: got %v, want %v", c.date, c.diaspora, got, c.want)
			}
		}
	}
}

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "calendar.json")
	f := &File{BuildID: "b", Schedules: []*Schedule{{ID: "x", Kind: Daily, Entries: []Entry{entry("2026-01-01", "a", nil)}}}}
	if err := Save(p, f); err != nil {
		t.Fatal(err)
	}
	g, err := Load(p)
	if err != nil || g.BuildID != "b" {
		t.Fatalf("Load = %+v, %v", g, err)
	}
	hits, err := g.On(day("2026-01-01"), true)
	if err != nil || len(hits) != 1 || hits[0].Entry.Refs[0].Ref != "a" {
		t.Fatalf("On = %+v, %v", hits, err)
	}
}
