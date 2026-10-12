package search

import (
	"database/sql"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite"

	"sefaria/internal/catalog"
	"sefaria/internal/corpus"
)

// Langs are the indexed languages; each has its own FTS5 table.
var Langs = []string{"he", "en"}

// A row's rowid is its book's position in search order and its slot, so FTS5's
// natural rowid order is the result order, a book is one rowid range, and a
// page cursor is just the last rowid.
const slotBits = 24

func RowID(pos, slot int) int64           { return int64(pos)<<slotBits | int64(slot) }
func SplitRowID(id int64) (pos, slot int) { return int(id >> slotBits), int(id & (1<<slotBits - 1)) }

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

// Stats counts the rows Write indexed per language.
type Stats struct{ Rows map[string]int }

// Write builds the index of the default versions of every book (or, if only is
// set, of the books it accepts) into path.
func Write(c *corpus.Corpus, path string, only func(*catalog.Book) bool, progress func(lang string, book int)) (Stats, error) {
	st := Stats{Rows: map[string]int{}}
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
			if b.Slots >= 1<<slotBits {
				return st, fmt.Errorf("%s: %d slots don't fit in a rowid", b.Title, b.Slots)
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
	for slot, seg := range c.Segments(v, 0, b.Slots) {
		t := Normalize(seg)
		if t == "" {
			continue
		}
		if _, err := put.Exec(RowID(pos, slot), t); err != nil {
			return fmt.Errorf("%s slot %d: %w", b.Title, slot, err)
		}
		st.Rows[lang]++
	}
	return nil
}
