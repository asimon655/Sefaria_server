package api

import (
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

type searchResp struct {
	Lang string
	Hits []struct {
		Ref, Human, Book, Snippet string
		HeRef                     string `json:"he_ref"`
	}
	Next  string
	Error *struct{ Code string }
}

func (r searchResp) refs() []string {
	var out []string
	for _, h := range r.Hits {
		out = append(out, h.Ref)
	}
	return out
}

func TestSearch(t *testing.T) {
	h := fixture(t)
	var r searchResp

	// Every default English Genesis segment holds "<b>x</b>"; the alternate version isn't indexed.
	get(t, h, "/v1/search?q=x", &r)
	all := []string{"Genesis.1.1", "Genesis.1.2", "Genesis.1.3", "Genesis.2.1", "Genesis.2.2", "Genesis.3.1", "Genesis.3.2"}
	if r.Lang != "en" || !slices.Equal(r.refs(), all) || r.Next != "" {
		t.Fatalf("q=x: %+v", r)
	}
	if hit := r.Hits[0]; hit.Snippet != "en0 <b>x</b>" || hit.Human != "Genesis 1:1" || hit.HeRef != "בראשית א:א" || hit.Book != "Genesis" {
		t.Errorf("hit: %+v", hit)
	}
	if get(t, h, "/v1/search?q=alt0", &r); len(r.Hits) != 0 {
		t.Errorf("non-default version indexed: %+v", r)
	}

	// Paging with the cursor walks the same list.
	var paged []string
	cursor := ""
	for range 5 {
		r = searchResp{}
		get(t, h, "/v1/search?q=x&limit=3&cursor="+cursor, &r)
		paged = append(paged, r.refs()...)
		if cursor = r.Next; cursor == "" {
			break
		}
	}
	if !slices.Equal(paged, all) {
		t.Errorf("paged = %v", paged)
	}

	// Hebrew is detected from the query; book and category filters.
	if get(t, h, "/v1/search?q=rashi1", &r); r.Lang != "en" || len(r.Hits) != 0 {
		t.Errorf("rashi1 in en: %+v", r)
	}
	if get(t, h, "/v1/search?q=rashi1&lang=he", &r); !slices.Equal(r.refs(), []string{"Rashi_on_Genesis.1.1.2"}) {
		t.Errorf("rashi1: %v", r.refs())
	}
	if get(t, h, "/v1/search?q=en*&book=Gen", &r); len(r.Hits) != 7 {
		t.Errorf("book filter: %v", r.refs())
	}
	if get(t, h, "/v1/search?q=hag*&lang=he&category=Liturgy", &r); !slices.Equal(r.refs(), []string{"Pesach_Haggadah,_Kadesh.1", "Pesach_Haggadah,_Kadesh.2", "Pesach_Haggadah,_Urchatz.1"}) {
		t.Errorf("category filter: %v", r.refs())
	}
	if get(t, h, "/v1/search?q=hag*&lang=he&category=Tanakh/Torah", &r); len(r.Hits) != 0 {
		t.Errorf("category excludes: %v", r.refs())
	}
	// In the fixture Tanakh is Genesis and Rashi, with the Haggadah between them.
	page := func(q string) []string {
		var refs []string
		cursor := ""
		for range 20 {
			r = searchResp{}
			get(t, h, q+"&cursor="+cursor, &r)
			refs = append(refs, r.refs()...)
			if cursor = r.Next; cursor == "" {
				break
			}
		}
		return refs
	}
	if got := page("/v1/search?q=ha*&lang=he&limit=1&category=Tanakh"); len(got) != 0 {
		t.Errorf("scattered category leaked the Haggadah: %v", got)
	}
	if got := page("/v1/search?q=ra*&lang=he&limit=2&category=Tanakh"); len(got) != 3 {
		t.Errorf("Rashi across the gap: %v", got)
	}

	for path, code := range map[string]int{
		"/v1/search?q=":                400,
		"/v1/search?q=x&lang=fr":       400,
		"/v1/search?q=x&cursor=!":      400,
		"/v1/search?q=x&book=Nope":     404,
		"/v1/search?q=x&category=Nope": 404,
	} {
		if rec := get(t, h, path, nil); rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
}

func TestComplete(t *testing.T) {
	h := fixture(t)
	var r struct {
		Items []struct{ Kind, Ref, Title, He, Book string }
	}
	get(t, h, "/v1/complete?q=gen", &r)
	if len(r.Items) != 2 || r.Items[0].Book != "Genesis" || r.Items[1].Book != "Rashi on Genesis" {
		t.Errorf("gen: %+v", r.Items)
	}
	get(t, h, "/v1/complete?q=Gen%201:2", &r)
	if len(r.Items) == 0 || r.Items[0].Kind != "ref" || r.Items[0].Ref != "Genesis.1.2" {
		t.Errorf("ref: %+v", r.Items)
	}
	get(t, h, "/v1/complete?q=הגדה", &r)
	if len(r.Items) != 1 || r.Items[0].Title != "Pesach Haggadah" {
		t.Errorf("he: %+v", r.Items)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(2, 3)
	now := time.Unix(0, 0)
	for i := range 3 {
		if !l.allow("a", now) {
			t.Fatalf("burst request %d refused", i)
		}
	}
	if l.allow("a", now) || !l.allow("b", now) {
		t.Fatal("bucket not per client")
	}
	if !l.allow("a", now.Add(500*time.Millisecond)) || l.allow("a", now.Add(500*time.Millisecond)) {
		t.Fatal("refill: one token per 1/rate seconds")
	}

	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Add("X-Forwarded-For", "6.6.6.6, 1.2.3.4")
	if ip := clientIP(r); ip != "1.2.3.4" {
		t.Errorf("behind proxy: %s", ip)
	}
	r.RemoteAddr = "9.9.9.9:5000"
	if ip := clientIP(r); ip != "9.9.9.9" {
		t.Errorf("direct: %s", ip)
	}
}
