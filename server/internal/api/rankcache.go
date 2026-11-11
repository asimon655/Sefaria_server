package api

import (
	"container/list"
	"strconv"
	"strings"
	"sync"
	"time"

	"sefaria/internal/search"
)

// A ranking is a ranked search's result: the verified rows, best first, with
// how each matched. A page of results is a slice of it.
type ranking struct {
	ids     []int64
	kinds   []search.Kind
	partial bool // cut short by time, not by the query's own limits
}

// rankCache keeps the last rankings, so the next page of a search (a third of
// the requests) is a lookup instead of the same search again. It is the
// server's one cache: a ranking is a function of the build and the query, like
// every response, and costs up to 18 KB.
//
// A partial ranking depends on how busy the server was, so it is kept only for
// partialTTL: long enough to page through, not long enough to stand for the query.
type rankCache struct {
	mu    sync.Mutex
	max   int
	order *list.List // of *rankEntry, the most recently used first
	byKey map[string]*list.Element
}

type rankEntry struct {
	key     string
	rk      *ranking
	expires time.Time // zero: never
}

const (
	rankCacheSize = 256
	partialTTL    = time.Minute
)

func newRankCache(max int) *rankCache {
	return &rankCache{max: max, order: list.New(), byKey: map[string]*list.Element{}}
}

// rankKey names a ranking: the language, the expanded query (its FTS5
// expression says every word and form) and the scope.
func rankKey(lang string, q []search.Clause, runs []run) string {
	var b strings.Builder
	b.WriteString(lang)
	b.WriteByte(0)
	b.WriteString(search.Expr(q))
	for _, r := range runs {
		b.WriteByte(0)
		b.WriteString(strconv.Itoa(r.lo))
		b.WriteByte('-')
		b.WriteString(strconv.Itoa(r.hi))
	}
	return b.String()
}

func (c *rankCache) get(key string, now time.Time) *ranking {
	c.mu.Lock()
	defer c.mu.Unlock()
	el := c.byKey[key]
	if el == nil {
		return nil
	}
	e := el.Value.(*rankEntry)
	if !e.expires.IsZero() && now.After(e.expires) {
		c.order.Remove(el)
		delete(c.byKey, key)
		return nil
	}
	c.order.MoveToFront(el)
	return e.rk
}

func (c *rankCache) put(key string, rk *ranking, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := &rankEntry{key: key, rk: rk}
	if rk.partial {
		e.expires = now.Add(partialTTL)
	}
	if el := c.byKey[key]; el != nil {
		el.Value = e
		c.order.MoveToFront(el)
		return
	}
	c.byKey[key] = c.order.PushFront(e)
	for c.order.Len() > c.max {
		old := c.order.Back()
		c.order.Remove(old)
		delete(c.byKey, old.Value.(*rankEntry).key)
	}
}
