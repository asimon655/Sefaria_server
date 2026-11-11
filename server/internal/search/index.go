package search

import (
	"database/sql"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
)

// Langs are the indexed languages; each has its own FTS5 table.
var Langs = []string{"he", "en"}

// A row's rowid is its prior bucket, then its place: its book's position in
// search order and its slot (SERVER_SPEC §6.6). FTS5 returns rows in rowid
// order, so within a bucket rows come in library order, a book is one range,
// and the most linked segments (bucket 0) come first.
const (
	slotBits  = 24
	placeBits = 40 // position (16 bits) and slot
	posLimit  = 1 << (placeBits - slotBits)
)

// IndexFormat 2 has prior buckets in the rowid and the df_* and meta tables.
const IndexFormat = 2

// Buckets is the number of prior buckets.
const Buckets = 4

// Bucket is the prior bucket of a segment with n links (see links.Table.Counts).
func Bucket(n int) int {
	switch {
	case n >= 16:
		return 0
	case n >= 4:
		return 1
	case n >= 1:
		return 2
	}
	return 3
}

// RowID is the place of a slot: the rowid in bucket 0, and the order of the library.
func RowID(pos, slot int) int64 {
	// pos == posLimit and slot == 1<<slotBits are the ends of ranges
	assert.That(pos >= 0 && pos <= posLimit && slot >= 0 && slot <= 1<<slotBits, "position %d, slot %d don't fit in a rowid", pos, slot)
	return int64(pos)<<slotBits | int64(slot)
}

// InBucket is the rowid of a place in bucket b; place -1 gives the rowid just
// before the bucket.
func InBucket(b int, place int64) int64 {
	assert.That(b >= 0 && b <= Buckets && place >= -1 && place <= 1<<placeBits, "bucket %d, place %d", b, place)
	return int64(b)<<placeBits + place
}

// Place drops the bucket from a rowid.
func Place(id int64) int64 { return id & (1<<placeBits - 1) }

// SplitRowID returns the book position and slot of a rowid (any bucket).
func SplitRowID(id int64) (pos, slot int) {
	id = Place(id)
	return int(id >> slotBits), int(id & (1<<slotBits - 1))
}

// Order is the search order of the catalog's books (catalog indexes): texts
// first, then commentaries and targumim (IsDependent), each in TOC order. A word in the
// Talmud thus comes before the same word in a Tanakh commentary, and a TOC
// category is at most two rowid runs. The index stores the order it was built
// with (table books), so readers never recompute it.
func Order(c *catalog.Catalog) []int {
	var texts, deps []int
	for i, b := range c.Books {
		if !IsDependent(b) {
			texts = append(texts, i)
		} else {
			deps = append(deps, i)
		}
	}
	return append(texts, deps...)
}

// Schema creates the contentless FTS5 tables. The text itself lives in the
// corpus (or, in a pack, in the stored responses), so the index keeps only tokens.
func Schema(lang string) string {
	return fmt.Sprintf(`CREATE VIRTUAL TABLE %s USING fts5(t, content='', columnsize=0, tokenize='unicode61 remove_diacritics 2');`, lang)
}

// IsDependent reports whether b is a commentary or targum: it has a dependence,
// or sits in a category such as "Modern Commentary on Tanakh" (many modern
// commentaries have no dependence field).
func IsDependent(b *catalog.Book) bool {
	if b.Dependence != "" {
		return true
	}
	for _, c := range b.Categories {
		if strings.Contains(c, "Commentary") || strings.Contains(c, "Targum") || strings.Contains(c, " on ") {
			return true
		}
	}
	return false
}

// Stats counts the rows and tokens Write indexed per language.
type Stats struct{ Rows, Tokens map[string]int }

// Write builds the index of the default versions of every book (or, if only is
// set, of the books it accepts) into path.
func Write(c *corpus.Corpus, path string, only func(*catalog.Book) bool, progress func(lang string, book int)) (Stats, error) {
	st := Stats{Rows: map[string]int{}, Tokens: map[string]int{}}
	tmp := path + ".tmp"
	os.Remove(tmp)
	defer os.Remove(tmp)
	db, err := sql.Open("sqlite", tmp)
	if err != nil {
		return st, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=OFF; PRAGMA synchronous=OFF; PRAGMA cache_size=-262144;"); err != nil {
		return st, err
	}
	order := Order(c.Catalog)
	if _, err := db.Exec("CREATE TABLE books(pos INTEGER PRIMARY KEY, title TEXT NOT NULL)"); err != nil {
		return st, err
	}
	for pos, i := range order {
		if _, err := db.Exec("INSERT INTO books(pos, title) VALUES(?, ?)", pos, c.Catalog.Books[i].Title); err != nil {
			return st, err
		}
	}
	for _, lang := range Langs {
		if _, err := db.Exec(Schema(lang)); err != nil {
			return st, err
		}
		tx, err := db.Begin()
		if err != nil {
			return st, err
		}
		put, err := tx.Prepare(fmt.Sprintf("INSERT INTO %s(rowid, t) VALUES(?, ?)", lang))
		if err != nil {
			return st, err
		}
		for pos, i := range order {
			b := c.Catalog.Books[i]
			if only != nil && !only(b) {
				continue
			}
			if b.Slots >= 1<<slotBits || pos >= posLimit {
				return st, fmt.Errorf("%s: position %d, %d slots don't fit in a rowid", b.Title, pos, b.Slots)
			}
			if err := indexBook(c, b, pos, lang, put, &st); err != nil {
				tx.Rollback()
				return st, err
			}
			if progress != nil {
				progress(lang, pos)
			}
		}
		if err := tx.Commit(); err != nil {
			return st, err
		}
		// One b-tree per table: the fastest layout for a read-only index.
		if _, err := db.Exec(fmt.Sprintf("INSERT INTO %s(%s) VALUES('optimize')", lang, lang)); err != nil {
			return st, err
		}
		// Document frequencies, for ranking (idf).
		if _, err := db.Exec(fmt.Sprintf(`CREATE VIRTUAL TABLE temp.v_%[1]s USING fts5vocab(main, %[1]s, row);
			CREATE TABLE df_%[1]s(term TEXT PRIMARY KEY, n INTEGER NOT NULL) WITHOUT ROWID;
			INSERT INTO df_%[1]s SELECT term, doc FROM temp.v_%[1]s;
			DROP TABLE temp.v_%[1]s;`, lang)); err != nil {
			return st, err
		}
	}
	if _, err := db.Exec("CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
		return st, err
	}
	meta := map[string]any{"format": IndexFormat}
	for _, lang := range Langs {
		meta["rows_"+lang] = st.Rows[lang]
		meta["tokens_"+lang] = st.Tokens[lang]
	}
	for k, v := range meta {
		if _, err := db.Exec("INSERT INTO meta(key, value) VALUES(?, ?)", k, fmt.Sprint(v)); err != nil {
			return st, err
		}
	}
	if _, err := db.Exec("VACUUM"); err != nil {
		return st, err
	}
	if err := db.Close(); err != nil {
		return st, err
	}
	return st, os.Rename(tmp, path)
}

func indexBook(c *corpus.Corpus, b *catalog.Book, pos int, lang string, put *sql.Stmt, st *Stats) error {
	v := b.DefaultVersion(lang)
	if v == nil {
		return nil
	}
	var links []int
	if c.Links != nil {
		links = c.Links.Counts(b.LinksOff, b.LinksN, b.LinksSpan, 0, b.Slots)
	}
	for slot, seg := range c.Segments(v, 0, b.Slots) {
		t := Normalize(seg)
		if t == "" {
			continue
		}
		bucket := Buckets - 1
		if links != nil {
			bucket = Bucket(links[slot])
		}
		if assert.On {
			p, sl := SplitRowID(InBucket(bucket, RowID(pos, slot)))
			assert.That(p == pos && sl == slot, "rowid of position %d, slot %d reads back as %d, %d", pos, slot, p, sl)
		}
		if _, err := put.Exec(InBucket(bucket, RowID(pos, slot)), t); err != nil {
			return fmt.Errorf("%s slot %d: %w", b.Title, slot, err)
		}
		st.Rows[lang]++
		st.Tokens[lang] += strings.Count(t, " ") + 1
	}
	return nil
}
