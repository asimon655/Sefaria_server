package api

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// The schema of /v1/toc.sqlite; the app's tests read the same file.
//
//go:embed testdata/toc_schema.sql
var tocSchema string

// TocDBVersion is the user_version of /v1/toc.sqlite.
const TocDBVersion = 1

type tocJSONNode struct {
	Kind      string        `json:"kind"`
	Title     string        `json:"title"`
	En        string        `json:"en"`
	He        string        `json:"he"`
	Desc      *bilingual    `json:"desc"`
	Short     *bilingual    `json:"short"`
	Dependent bool          `json:"dependent"`
	Children  []tocJSONNode `json:"children"`
}

type bilingual struct{ En, He string }

// tocDB turns the /v1/toc JSON into the SQLite file of /v1/toc.sqlite: the tree as
// toc_node rows in pre-order, and the build id in meta. It returns the file and its gzip.
func tocDB(toc []byte) (raw, gz []byte, err error) {
	var t struct {
		BuildID string        `json:"build_id"`
		Tree    []tocJSONNode `json:"tree"`
	}
	if err := json.Unmarshal(toc, &t); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "tocdb")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "toc.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(tocSchema); err != nil {
		return nil, nil, fmt.Errorf("schema: %w", err)
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO meta VALUES('build_id', ?)`, t.BuildID); err != nil {
		return nil, nil, err
	}
	ins, err := tx.Prepare(`INSERT INTO toc_node VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, nil, err
	}
	next := 0
	var add func(n *tocJSONNode, parent any) error
	add = func(n *tocJSONNode, parent any) error {
		id := next
		next++
		var d, s bilingual
		if n.Desc != nil {
			d = *n.Desc
		}
		if n.Short != nil {
			s = *n.Short
		}
		if _, err := ins.Exec(id, parent, n.Kind, n.En, n.He, n.Title, d.En, d.He, s.En, s.He, n.Dependent); err != nil {
			return err
		}
		for i := range n.Children {
			if err := add(&n.Children[i], id); err != nil {
				return err
			}
		}
		return nil
	}
	for i := range t.Tree {
		if err := add(&t.Tree[i], nil); err != nil {
			return nil, nil, err
		}
	}
	ins.Close()
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	if _, err := db.Exec(`VACUUM`); err != nil {
		return nil, nil, err
	}
	if err := db.Close(); err != nil {
		return nil, nil, err
	}
	if raw, err = os.ReadFile(path); err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	zw.Write(raw)
	zw.Close()
	return raw, buf.Bytes(), nil
}
