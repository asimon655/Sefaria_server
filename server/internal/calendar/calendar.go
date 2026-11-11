// Package calendar holds the daily and weekly learning schedules of a corpus
// build (<build>/calendar.json, written by sefaria-calendar) and answers
// "what is learnt on this date". See docs/SERVER_SPEC.md §6.7.
package calendar

import (
	"encoding/json"
	"os"
	"slices"
	"time"

	"sefaria/internal/assert"
)

// How an entry's date relates to the day asked about.
const (
	Daily      = "daily"       // the entry for that exact date
	WeekAhead  = "week_ahead"  // the first entry on or after the date, within 6 days (parasha of the coming Shabbat)
	WeekBehind = "week_behind" // the last entry on or before the date, within 6 days (a week that started on Sunday)
)

// Text is an English/Hebrew pair.
type Text struct {
	En string `json:"en"`
	He string `json:"he"`
}

// Ref is a resolved ref in the forms the API returns elsewhere.
type Ref struct {
	Ref   string `json:"ref"`
	Human string `json:"human"`
	He    string `json:"he_ref"`
	Book  string `json:"book"`
}

// Entry is one date of a schedule.
type Entry struct {
	Date     string           `json:"date"`               // YYYY-MM-DD
	Diaspora *bool            `json:"diaspora,omitempty"` // set when Israel and the diaspora differ (parasha)
	Display  Text             `json:"display"`
	Refs     []Ref            `json:"refs"`
	Aliyot   []Ref            `json:"aliyot,omitempty"`
	Haftarot map[string][]Ref `json:"haftarot,omitempty"` // by custom: ashkenazi, sephardi
	Note     *Text            `json:"note,omitempty"`     // a special Shabbat
}

// Schedule is one learning cycle, entries sorted by date.
type Schedule struct {
	ID      string  `json:"id"`
	Title   Text    `json:"title"`
	Kind    string  `json:"kind"`
	Entries []Entry `json:"entries"`
}

// File is calendar.json.
type File struct {
	BuildID   string      `json:"build_id"`
	Schedules []*Schedule `json:"schedules"`
}

func Save(path string, f *File) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// Calendar is a loaded calendar.json for lookups. Entries stay as raw JSON
// (about 60,000 of them) and are decoded only when a day asks for them.
type Calendar struct {
	BuildID   string
	schedules []indexed
}

type indexed struct {
	*Schedule // without entries
	dates     []string
	diaspora  []int8 // -1 unset, 0 Israel, 1 diaspora
	raw       []json.RawMessage
}

func Load(path string) (*Calendar, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(b)
}

func parse(b []byte) (*Calendar, error) {
	var f struct {
		BuildID   string `json:"build_id"`
		Schedules []struct {
			ID      string            `json:"id"`
			Title   Text              `json:"title"`
			Kind    string            `json:"kind"`
			Entries []json.RawMessage `json:"entries"`
		} `json:"schedules"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	c := &Calendar{BuildID: f.BuildID}
	for _, s := range f.Schedules {
		ix := indexed{Schedule: &Schedule{ID: s.ID, Title: s.Title, Kind: s.Kind}, raw: s.Entries}
		for _, r := range s.Entries {
			var e struct {
				Date     string `json:"date"`
				Diaspora *bool  `json:"diaspora"`
			}
			if err := json.Unmarshal(r, &e); err != nil {
				return nil, err
			}
			assert.That(len(ix.dates) == 0 || ix.dates[len(ix.dates)-1] <= e.Date, "schedule %s: %s is out of order; a day is found by binary search", s.ID, e.Date)
			ix.dates = append(ix.dates, e.Date)
			ix.diaspora = append(ix.diaspora, flag(e.Diaspora))
		}
		c.schedules = append(c.schedules, ix)
	}
	return c, nil
}

func flag(b *bool) int8 {
	switch {
	case b == nil:
		return -1
	case *b:
		return 1
	}
	return 0
}

// Index returns f ready for lookups, as Load would after Save.
func (f *File) Index() (*Calendar, error) {
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return parse(b)
}

// Hit is a schedule's entry for a day.
type Hit struct {
	Schedule *Schedule
	Entry    *Entry
}

// On returns, in schedule order, each schedule's entry for date. Entries with
// a Diaspora flag count only when it matches diaspora.
func (c *Calendar) On(date time.Time, diaspora bool) ([]Hit, error) {
	day := date.Format(time.DateOnly)
	week := date.AddDate(0, 0, 6).Format(time.DateOnly)
	weekAgo := date.AddDate(0, 0, -6).Format(time.DateOnly)
	want := flag(&diaspora)
	var out []Hit
	for _, s := range c.schedules {
		ok := func(j int) bool { return s.diaspora[j] < 0 || s.diaspora[j] == want }
		i, _ := slices.BinarySearch(s.dates, day) // first entry dated on or after day
		hit := -1
		switch s.Kind {
		case Daily:
			for j := i; j < len(s.dates) && s.dates[j] == day && hit < 0; j++ {
				if ok(j) {
					hit = j
				}
			}
		case WeekAhead:
			for j := i; j < len(s.dates) && s.dates[j] <= week && hit < 0; j++ {
				if ok(j) {
					hit = j
				}
			}
		case WeekBehind:
			for i < len(s.dates) && s.dates[i] == day {
				i++ // include entries dated today
			}
			for j := i - 1; j >= 0 && s.dates[j] >= weekAgo && hit < 0; j-- {
				if ok(j) {
					hit = j
				}
			}
		}
		if hit >= 0 {
			var e Entry
			if err := json.Unmarshal(s.raw[hit], &e); err != nil {
				return nil, err
			}
			out = append(out, Hit{s.Schedule, &e})
		}
	}
	return out, nil
}
