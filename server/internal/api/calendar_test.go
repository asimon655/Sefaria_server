package api

import (
	"path/filepath"
	"testing"

	"sefaria/internal/calendar"
)

type calendarResp struct {
	Date     string
	Diaspora bool
	Items    []struct {
		ID      string
		Display calendar.Text
		Date    string
		Ref     string
		Refs    []calendar.Ref
		Aliyot  []calendar.Ref
		Note    *calendar.Text
	}
	Error *struct{ Code string }
}

func TestCalendar(t *testing.T) {
	h, c := fixtureCorpus(t)
	if rec := get(t, h, "/v1/calendar?date=2026-10-12", nil); rec.Code != 503 {
		t.Fatalf("no calendar.json: %d", rec.Code)
	}

	yes, no := true, false
	gen := func(r, human string) calendar.Ref { return calendar.Ref{Ref: r, Human: human, Book: "Genesis"} }
	f := &calendar.File{BuildID: "test-build", Schedules: []*calendar.Schedule{
		{ID: "parashat_hashavua", Kind: calendar.WeekAhead, Entries: []calendar.Entry{
			{Date: "2026-10-17", Diaspora: &yes, Display: calendar.Text{En: "Noach"}, Refs: []calendar.Ref{gen("Genesis.2", "Genesis 2")},
				Aliyot:   []calendar.Ref{gen("Genesis.2.1", "Genesis 2:1"), gen("Genesis.2.2", "Genesis 2:2")},
				Haftarot: map[string][]calendar.Ref{"ashkenazi": {gen("Genesis.3.1", "Genesis 3:1")}, "sephardi": {gen("Genesis.3.2", "Genesis 3:2")}},
				Note:     &calendar.Text{En: "Shabbat Shuva", He: "שבת שובה"}},
			{Date: "2026-10-17", Diaspora: &no, Display: calendar.Text{En: "Israel"}, Refs: []calendar.Ref{gen("Genesis.3", "Genesis 3")}},
		}},
		{ID: "daf_yomi", Kind: calendar.Daily, Entries: []calendar.Entry{
			{Date: "2026-10-12", Display: calendar.Text{En: "Two"}, Refs: []calendar.Ref{gen("Genesis.1.1", "Genesis 1:1"), gen("Genesis.1.3", "Genesis 1:3")}},
		}},
	}}
	must(t, calendar.Save(filepath.Join(c.Dir, "calendar.json"), f))
	h, err := New(c)
	must(t, err)

	var r calendarResp
	get(t, h, "/v1/calendar?date=2026-10-12", &r)
	if r.Date != "2026-10-12" || !r.Diaspora || len(r.Items) != 3 {
		t.Fatalf("calendar: %+v", r)
	}
	p, haf, daf := r.Items[0], r.Items[1], r.Items[2]
	if p.ID != "parashat_hashavua" || p.Display.En != "Noach" || p.Date != "2026-10-17" || p.Ref != "Genesis.2" || len(p.Aliyot) != 2 || p.Refs != nil || p.Note.He != "שבת שובה" {
		t.Errorf("parasha: %+v", p)
	}
	if haf.ID != "haftarah" || haf.Ref != "Genesis.3.1" || haf.Date != "2026-10-17" {
		t.Errorf("haftarah: %+v", haf)
	}
	if daf.ID != "daf_yomi" || daf.Date != "" || daf.Ref != "Genesis.1.1" || len(daf.Refs) != 2 {
		t.Errorf("daf: %+v", daf)
	}

	r = calendarResp{}
	get(t, h, "/v1/calendar?date=2026-10-13&custom=sephardi", &r)
	if len(r.Items) != 2 || r.Items[1].Ref != "Genesis.3.2" {
		t.Errorf("sephardi: %+v", r)
	}
	r = calendarResp{}
	get(t, h, "/v1/calendar?date=2026-10-17&diaspora=0", &r)
	if len(r.Items) != 1 || r.Items[0].Display.En != "Israel" || r.Items[0].Date != "" || r.Diaspora {
		t.Errorf("Israel: %+v", r)
	}

	for _, bad := range []string{"", "?date=12-10-2026", "?date=2026-10-12&custom=x"} {
		if rec := get(t, h, "/v1/calendar"+bad, nil); rec.Code != 400 {
			t.Errorf("%q: %d", bad, rec.Code)
		}
	}

	// A calendar.json from another build is refused.
	f.BuildID = "other"
	must(t, calendar.Save(filepath.Join(c.Dir, "calendar.json"), f))
	if _, err := New(c); err == nil {
		t.Error("calendar from another build accepted")
	}
}
