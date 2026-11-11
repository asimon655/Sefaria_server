package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"sefaria/internal/search"
)

type searchResp struct {
	Lang string
	Hits []struct {
		Ref, Human, Book, Snippet, Match string
		HeRef                            string `json:"he_ref"`
	}
	Forms map[string][]string
	Total int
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
	if get(t, h, "/v1/search?q=x&book=Gen", &r); len(r.Hits) != 7 {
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
	if got := page("/v1/search?q=hag*&lang=he&limit=1&category=Tanakh"); len(got) != 0 {
		t.Errorf("scattered category leaked the Haggadah: %v", got)
	}
	if got := page("/v1/search?q=ras*&lang=he&limit=2&category=Tanakh"); len(got) != 3 {
		t.Errorf("Rashi across the gap: %v", got)
	}

	for path, code := range map[string]int{
		"/v1/search?q=":                400,
		"/v1/search?q=x&lang=fr":       400,
		"/v1/search?q=x&cursor=!":      400,
		"/v1/search?q=x&book=Nope":     404,
		"/v1/search?q=x&category=Nope": 404,
		"/v1/search?q=" + strings.Repeat("x+", search.MaxQueryWords+1): 400, // too many words
		"/v1/search?q=" + strings.Repeat("x", search.MaxQueryRunes+1):  400, // too long
		"/v1/search?q=x" + strings.Repeat("&drop=y", maxDrop+1):        400,
		"/v1/search?q=" + strings.Repeat("x+", search.MaxQueryWords-1): 200,
	} {
		if rec := get(t, h, path, nil); rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
}

// Forms, tiers, ranking and scope (SERVER_SPEC §6.6), on Leviticus with the
// forms table of search/testdata/forms.tsv.
func TestSearchForms(t *testing.T) {
	h := fixture(t)
	var r searchResp
	refs := func(path string) []string {
		t.Helper()
		r = searchResp{}
		if rec := get(t, h, path, &r); rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return r.refs()
	}
	q := "/v1/search?q=" + url.QueryEscape("שבת")
	// Ranked: the exact hit first; the prefix form (השבת) after it.
	if got := refs(q); !slices.Equal(got, []string{"Leviticus.1.2", "Leviticus.1.1"}) || r.Hits[0].Match != "exact" || r.Hits[1].Match != "prefix" || r.Total != 2 {
		t.Errorf("ranked: %v %+v", got, r)
	}
	if !slices.Equal(r.Forms["שבת"], []string{"בשבת", "השבת"}) {
		t.Errorf("forms: %v", r.Forms)
	}
	if !strings.Contains(r.Hits[1].Snippet, "<b>הַשַּׁבָּת</b>") {
		t.Errorf("snippet: %s", r.Hits[1].Snippet)
	}
	// Library order: tier 1, then tier 2, one hit a page.
	var paged []string
	cursor := ""
	for range 5 {
		paged = append(paged, refs(q+"&order=library&limit=1&cursor="+url.QueryEscape(cursor))...)
		if cursor = r.Next; cursor == "" {
			break
		}
	}
	if !slices.Equal(paged, []string{"Leviticus.1.2", "Leviticus.1.1"}) {
		t.Errorf("library pages: %v", paged)
	}
	if got := refs(q + "&expand=0"); !slices.Equal(got, []string{"Leviticus.1.2"}) || r.Forms != nil {
		t.Errorf("expand=0: %v %v", got, r.Forms)
	}
	if got := refs(q + "&drop=" + url.QueryEscape("השבת")); !slices.Equal(got, []string{"Leviticus.1.2"}) {
		t.Errorf("drop: %v", got)
	}
	// שה matches השה, not משה.
	if got := refs("/v1/search?q=" + url.QueryEscape("שה")); !slices.Equal(got, []string{"Leviticus.1.4"}) {
		t.Errorf("שה: %v", got)
	}
	// All forms: ויאמר is a form of אמר.
	if got := refs("/v1/search?q=" + url.QueryEscape("אמר")); len(got) != 0 {
		t.Errorf("אמר without all forms: %v", got)
	}
	if got := refs("/v1/search?q=" + url.QueryEscape("אמר") + "&forms=all"); !slices.Equal(got, []string{"Leviticus.1.3"}) || r.Hits[0].Match != "form" {
		t.Errorf("אמר, all forms: %v", got)
	}
	// Scope: the union of repeated books and categories.
	if got := refs(q + "&book=Genesis&book=Leviticus"); len(got) != 2 {
		t.Errorf("two books: %v", got)
	}
	if got := refs(q + "&category=Liturgy&book=Genesis"); len(got) != 0 {
		t.Errorf("scope without Leviticus: %v", got)
	}
	if got := refs(q + "&category=Liturgy&category=Tanakh/Torah"); len(got) != 2 {
		t.Errorf("two categories: %v", got)
	}
	for path, code := range map[string]int{
		q + "&order=x":                  400,
		q + "&cursor=zz":                400,
		q + "&order=library&cursor=3.a": 400,
		q + "&book=Leviticus&book=Nope": 404,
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
	// a named place in a book (sections_test.go has the rest)
	get(t, h, "/v1/complete?q=%D7%A7%D7%93%D7%A9", &r) // קדש
	if len(r.Items) != 1 || r.Items[0].Kind != "section" || r.Items[0].Ref != "Pesach_Haggadah,_Kadesh" || r.Items[0].He != "הגדה של פסח - קדש" {
		t.Errorf("section: %+v", r.Items)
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
	r.Header.Add("X-Forwarded-For", "10.0.0.1")
	for proxies, want := range map[int]string{0: "127.0.0.1", 1: "10.0.0.1", 2: "1.2.3.4", 3: "6.6.6.6", 4: "127.0.0.1"} {
		if ip := clientIP(r, proxies); ip != want {
			t.Errorf("behind %d proxies: %s, want %s", proxies, ip, want)
		}
	}
	r.RemoteAddr = "9.9.9.9:5000" // not our proxy: the header proves nothing
	if ip := clientIP(r, 1); ip != "9.9.9.9" {
		t.Errorf("direct: %s", ip)
	}
	r.RemoteAddr = "[2001:db8:1:2:3:4:5:6]:5000" // an IPv6 client counts by its /64
	if ip := clientIP(r, 1); ip != "2001:db8:1:2::/64" {
		t.Errorf("ipv6: %s", ip)
	}
}

// The next page of a ranked search comes from the cached ranking, and a search
// that finds no free slot is refused instead of queued forever.
func TestSearchCacheAndSlots(t *testing.T) {
	h, _ := fixtureCorpus(t)
	s := h.(*handler).s
	var a, b searchResp
	get(t, h, "/v1/search?q=x&limit=3", &a)
	if len(a.Hits) != 3 || a.Next == "" {
		t.Fatalf("first page: %+v", a)
	}
	if n := s.ranks.order.Len(); n != 1 {
		t.Fatalf("%d rankings cached, want 1", n)
	}
	// every slot taken: a new search is refused, a cached ranking's next page still answers
	for range cap(s.searching) {
		s.searching <- struct{}{}
	}
	if rec := get(t, h, "/v1/search?q=x&limit=3&cursor="+a.Next, &b); rec.Code != 200 || len(b.Hits) != 3 || b.Hits[0].Ref == a.Hits[0].Ref {
		t.Errorf("second page from the cache: %d %+v", rec.Code, b)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client gave up: no need to wait a second for the refusal
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/search?q=en1", nil).WithContext(ctx))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "search_busy") || rec.Header().Get("Retry-After") == "" {
		t.Errorf("busy: %d %s", rec.Code, rec.Body)
	}
	for range cap(s.searching) {
		<-s.searching
	}
	if rec := get(t, h, "/v1/search?q=en1", nil); rec.Code != 200 {
		t.Errorf("after the slots freed: %d", rec.Code)
	}
}

func TestRankCache(t *testing.T) {
	c := newRankCache(2)
	now := time.Unix(0, 0)
	full, part := &ranking{ids: []int64{1}}, &ranking{ids: []int64{2}, partial: true}
	c.put("a", full, now)
	c.put("b", part, now)
	if c.get("a", now) != full || c.get("b", now) != part {
		t.Fatal("not cached")
	}
	if c.get("b", now.Add(partialTTL+time.Second)) != nil || c.get("a", now.Add(24*time.Hour)) != full {
		t.Error("a partial ranking expires; a complete one doesn't")
	}
	c.put("b", part, now)
	c.get("a", now) // a is now the most recently used
	c.put("c", full, now)
	if c.get("b", now) != nil || c.get("a", now) == nil || c.get("c", now) == nil {
		t.Error("the least recently used ranking should have gone")
	}
}
