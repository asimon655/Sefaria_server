package search

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"sefaria/internal/assert"
)

// A Term is one search term: a single token or a phrase, the last token
// optionally a prefix.
type Term struct {
	Tokens []string
	Prefix bool
}

// minPrefix is the shortest prefix searched as one; a shorter word* matches
// exactly. Two letters expand to much of the vocabulary: the index takes
// 0.4 s to merge the words that start with שב before its first row, against
// 35 ms for שבת.
const minPrefix = 3

// Limits on a query, in letters and in words. A longer one is refused (bad_param)
// instead of costing a whole search: 2,000 words took every core for 2 s.
const (
	MaxQueryRunes = 300
	MaxQueryWords = 32
)

// TooLong reports whether q (as typed) or its parsed terms pass the limits.
func TooLong(q string, terms []Term) bool {
	words := 0
	for _, t := range terms {
		words += len(t.Tokens)
	}
	return utf8.RuneCountInString(q) > MaxQueryRunes || words > MaxQueryWords
}

// Parse reads a user's query: words (all must match), "quoted phrases" and
// word* prefixes. A " inside a word is a gershayim (רש"י), not a phrase quote.
func Parse(q string) []Term {
	var terms []Term
	// A phrase, or a word the normaliser splits (אל־הארץ), is one term.
	add := func(s string) {
		toks := strings.Fields(Normalize(s))
		if len(toks) == 0 {
			return
		}
		prefix := strings.HasSuffix(strings.TrimSpace(s), "*") && utf8.RuneCountInString(toks[len(toks)-1]) >= minPrefix
		terms = append(terms, Term{Tokens: toks, Prefix: prefix})
	}
	rs := []rune(q)
	space := func(i int) bool { return i < 0 || i >= len(rs) || unicode.IsSpace(rs[i]) }
	start, inPhrase := 0, false
	for i := 0; i <= len(rs); i++ {
		switch {
		case i == len(rs):
			add(string(rs[start:i]))
		case rs[i] == '"' && !inPhrase && space(i-1):
			start, inPhrase = i+1, true
		case rs[i] == '"' && inPhrase && space(i+1):
			add(string(rs[start:i]))
			start, inPhrase = i+1, false
		case space(i) && !inPhrase:
			add(string(rs[start:i]))
			start = i + 1
		}
	}
	return terms
}

// IsHebrew reports whether q contains a Hebrew letter.
func IsHebrew(q string) bool {
	for _, r := range q {
		if r >= 0x05D0 && r <= 0x05EA {
			return true
		}
	}
	return false
}

// Index is an open, read-only search.sqlite. Books holds the titles in search
// order: the book of rowid r is Books[pos] where pos, _ = SplitRowID(r).
type Index struct {
	db    *sql.DB
	Books []string
	// From the meta table (format 2): rows and mean tokens per row by language.
	// An older index has neither, nor the df_* tables: it searches, but ranks
	// with equal idf and length.
	Format int
	Rows   map[string]int
	AvgLen map[string]float64
}

// Open opens the index for up to conns queries at a time. The file is mapped
// (it is immutable, and the page cache is shared with every other connection),
// so a connection's first query doesn't start by filling a cache of its own.
func Open(path string, conns int) (*Index, error) {
	u := url.URL{Scheme: "file", Opaque: url.PathEscape(path)}
	u.RawQuery = "mode=ro&immutable=1&_pragma=" + url.QueryEscape("mmap_size(4294967296)")
	db, err := sql.Open("sqlite", strings.ReplaceAll(u.String(), "%2F", "/"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	ix := &Index{db: db}
	rows, err := db.Query("SELECT title FROM books ORDER BY pos")
	if err != nil {
		db.Close()
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			db.Close()
			return nil, err
		}
		ix.Books = append(ix.Books, t)
	}
	if err := rows.Err(); err != nil {
		db.Close()
		return nil, err
	}
	if err := ix.readMeta(); err != nil {
		db.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *Index) readMeta() error {
	ix.Format, ix.Rows, ix.AvgLen = 1, map[string]int{}, map[string]float64{}
	var n int
	if err := ix.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name = 'meta'").Scan(&n); err != nil || n == 0 {
		return err
	}
	rows, err := ix.db.Query("SELECT key, value FROM meta")
	if err != nil {
		return err
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		m[k] = v
	}
	fmt.Sscan(m["format"], &ix.Format)
	for _, lang := range Langs {
		var r, t int
		fmt.Sscan(m["rows_"+lang], &r)
		fmt.Sscan(m["tokens_"+lang], &t)
		ix.Rows[lang] = r
		if r > 0 {
			ix.AvgLen[lang] = float64(t) / float64(r)
		}
	}
	return rows.Err()
}

// DF returns the number of rows of lang containing each term (0 if none, or if
// the index has no df tables).
func (ix *Index) DF(ctx context.Context, lang string, terms []string) (map[string]int, error) {
	df := map[string]int{}
	if ix.Format < 2 || len(terms) == 0 {
		return df, nil
	}
	if lang != "he" && lang != "en" {
		return nil, fmt.Errorf("unknown language %q", lang)
	}
	args := make([]any, len(terms))
	for i, t := range terms {
		args[i] = t
	}
	rows, err := ix.db.QueryContext(ctx, fmt.Sprintf("SELECT term, n FROM df_%s WHERE term IN (?%s)", lang, strings.Repeat(",?", len(terms)-1)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		df[t] = n
	}
	return df, rows.Err()
}

func (ix *Index) Close() error { return ix.db.Close() }

// Search returns up to limit rowids of lang's table that are candidates for q
// (Match decides), in rowid order, with after < rowid < before.
func (ix *Index) Search(ctx context.Context, lang string, q []Clause, after, before int64, limit int) ([]int64, error) {
	c, err := ix.Open(ctx, lang, Expr(q), after, before)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Next(limit)
}

// A Cursor reads the rowids matching an expression, in rowid order. It holds
// one of the index's connections until it is closed.
//
// One cursor for a whole search, not a query per batch: before its first row
// the index merges the lists of every word the expression names, and a prefix
// names thousands (0.4 s for שב*), so a search that asked again for each batch
// of candidates paid that many times over.
type Cursor struct {
	rows *sql.Rows
	last int64
	done bool
}

// Open starts reading the rowids of lang's table that are candidates for the
// FTS5 MATCH expression expr, with after < rowid < before.
func (ix *Index) Open(ctx context.Context, lang, expr string, after, before int64) (*Cursor, error) {
	if lang != "he" && lang != "en" {
		return nil, fmt.Errorf("unknown language %q", lang)
	}
	rows, err := ix.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT rowid FROM %s WHERE %s MATCH ? AND rowid > ? AND rowid < ? ORDER BY rowid", lang, lang),
		expr, after, before)
	if err != nil {
		return nil, err
	}
	return &Cursor{rows: rows, last: after}, nil
}

// Next returns the next rowids, up to n; fewer than n means there are no more.
func (c *Cursor) Next(n int) ([]int64, error) {
	if c.done {
		return nil, nil
	}
	ids := make([]int64, 0, n)
	for len(ids) < n && c.rows.Next() {
		var id int64
		if err := c.rows.Scan(&id); err != nil {
			return nil, err
		}
		assert.That(id > c.last, "rowid %d after %d: the index must return rows in rowid order", id, c.last)
		c.last = id
		ids = append(ids, id)
	}
	if len(ids) < n {
		c.done = true
		if err := c.rows.Err(); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// Close releases the cursor's connection.
func (c *Cursor) Close() { c.rows.Close() }

// SnippetWords is the length of a snippet cut from a long segment.
const SnippetWords = 40

// Snippet returns text (HTML) as plain text with the words matching q in <b>;
// a segment longer than SnippetWords is cut around the first match. Words are
// matched one by one, so a phrase's words are bold wherever they occur.
func Snippet(text string, q []Clause) string {
	match := func(word string) bool {
		for _, tok := range strings.Fields(Normalize(word)) {
			tok = Fold(tok)
			for _, c := range q {
				for _, w := range c {
					if _, ok := w.match(tok); ok {
						return true
					}
				}
			}
		}
		return false
	}
	words := strings.Fields(plain(text))
	first := -1
	for i, w := range words {
		if match(w) {
			if first < 0 {
				first = i
			}
			words[i] = "<b>" + w + "</b>"
		}
	}
	if len(words) <= SnippetWords {
		return strings.Join(words, " ")
	}
	from := max(0, first-SnippetWords/4)
	to := min(len(words), from+SnippetWords)
	from = max(0, to-SnippetWords)
	s := strings.Join(words[from:to], " ")
	if from > 0 {
		s = "… " + s
	}
	if to < len(words) {
		s += " …"
	}
	return s
}

// plain removes tags (inline ones without a space, as Normalize treats them)
// and decodes the few entities the texts use.
func plain(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '<' {
			if j := strings.IndexByte(s[i:], '>'); j >= 0 {
				if !inline(s[i+1 : i+j]) {
					b.WriteByte(' ')
				}
				i += j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return entities.Replace(b.String())
}

var entities = strings.NewReplacer("&nbsp;", " ", "&thinsp;", " ", "&amp;", "&", "&lt;", "‹", "&gt;", "›", "&quot;", `"`, "&#39;", "'")
