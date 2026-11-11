package api

import (
	"fmt"
	"net/http"
	"time"

	"sefaria/internal/calendar"
)

// calendarItem is one schedule's learning for the day (SERVER_SPEC §6.7). The
// top-level ref is the first of refs; refs is omitted when there is only one.
type calendarItem struct {
	ID      string         `json:"id"`
	Title   calendar.Text  `json:"title"`
	Display calendar.Text  `json:"display"`
	Date    string         `json:"date,omitempty"` // the entry's own date when it isn't the day asked (a weekly item)
	Note    *calendar.Text `json:"note,omitempty"`
	calendar.Ref
	Refs   []calendar.Ref `json:"refs,omitempty"`
	Aliyot []calendar.Ref `json:"aliyot,omitempty"`
}

var haftarahTitle = calendar.Text{En: "Haftarah", He: "הפטרה"}

// loadCalendar reads calendar.json; one from another build is an error.
func loadCalendar(path, buildID string) (*calendar.Calendar, error) {
	f, err := calendar.Load(path)
	if err != nil {
		return nil, err
	}
	if f.BuildID != buildID {
		return nil, fmt.Errorf("calendar.json: build %q, want %q (run sefaria-calendar)", f.BuildID, buildID)
	}
	return f, nil
}

// calendar answers GET /v1/calendar?date=YYYY-MM-DD&diaspora=1&custom=sephardi.
// The date is required: "today" depends on the reader's time zone, and the
// response must stay a pure function of the URL to be cacheable.
func (s *Server) calendar(w http.ResponseWriter, r *http.Request) {
	if s.cal == nil {
		s.fail(w, r, http.StatusServiceUnavailable, "calendar_unavailable", "this build has no calendar")
		return
	}
	q := r.URL.Query()
	day, err := time.Parse(time.DateOnly, q.Get("date"))
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "bad_param", "date must be YYYY-MM-DD")
		return
	}
	diaspora := q.Get("diaspora") != "0" // default: diaspora, like Sefaria
	custom := q.Get("custom")
	switch custom {
	case "":
		custom = "ashkenazi"
	case "ashkenazi", "sephardi":
	default:
		s.fail(w, r, http.StatusBadRequest, "bad_param", "custom must be ashkenazi or sephardi")
		return
	}
	date := day.Format(time.DateOnly)
	items := []calendarItem{}
	hits, err := s.cal.On(day, diaspora)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	for _, h := range hits {
		e := h.Entry
		if len(e.Refs) == 0 { // the calendar step drops entries without a ref; an older file may have one
			continue
		}
		it := calendarItem{ID: h.Schedule.ID, Title: h.Schedule.Title, Display: e.Display, Note: e.Note, Ref: e.Refs[0], Aliyot: e.Aliyot}
		if e.Date != date {
			it.Date = e.Date
		}
		if len(e.Refs) > 1 {
			it.Refs = e.Refs
		}
		items = append(items, it)
		haf := e.Haftarot[custom]
		if haf == nil {
			haf = e.Haftarot["ashkenazi"]
		}
		if len(haf) > 0 {
			hi := calendarItem{ID: "haftarah", Title: haftarahTitle, Date: it.Date, Ref: haf[0], Display: calendar.Text{En: haf[0].Human, He: haf[0].He}}
			if len(haf) > 1 {
				hi.Refs = haf
				last := haf[len(haf)-1]
				hi.Display.En += " … " + last.Human
				hi.Display.He += " … " + last.He
			}
			items = append(items, hi)
		}
	}
	s.json(w, r, map[string]any{"date": date, "diaspora": diaspora, "custom": custom, "items": items})
}
