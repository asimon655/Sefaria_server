// Package corpus gives read-only access to a corpus build: the catalog plus
// memory-mapped text.txt and offsets.bin (see docs/SERVER_SPEC.md §4).
package corpus

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"sefaria/internal/catalog"
	"sefaria/internal/links"
)

type Corpus struct {
	Dir     string
	Catalog *catalog.Catalog
	Links   links.Table // nil for builds without links.bin
	text    []byte
	offsets []byte
}

// OpenCurrent opens the build named in <root>/CURRENT.
func OpenCurrent(root string) (*Corpus, error) {
	id, err := os.ReadFile(filepath.Join(root, "CURRENT"))
	if err != nil {
		return nil, err
	}
	return Open(filepath.Join(root, strings.TrimSpace(string(id))))
}

func Open(dir string) (*Corpus, error) {
	cat, err := catalog.Load(filepath.Join(dir, "catalog.json"))
	if err != nil {
		return nil, err
	}
	c := &Corpus{Dir: dir, Catalog: cat}
	if c.text, err = mmap(filepath.Join(dir, "text.txt")); err != nil {
		return nil, err
	}
	if c.offsets, err = mmap(filepath.Join(dir, "offsets.bin")); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, "links.bin")); err == nil {
		if c.Links, err = mmap(filepath.Join(dir, "links.bin")); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func mmap(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() == 0 {
		return nil, nil
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap %s: %w", path, err)
	}
	return b, nil
}

func (c *Corpus) offset(v *catalog.Version, slot int) int64 {
	i := (v.OffIndex + int64(slot)) * 4
	return v.Base + int64(binary.LittleEndian.Uint32(c.offsets[i:]))
}

// Lines returns the raw lines (each ending in '\n') of slots [start, end) of version v.
func (c *Corpus) Lines(v *catalog.Version, start, end int) []byte {
	return c.text[c.offset(v, start):c.offset(v, end)]
}

// Segments returns the segments of slots [start, end) of version v.
func (c *Corpus) Segments(v *catalog.Version, start, end int) []string {
	lines := c.Lines(v, start, end)
	if len(lines) == 0 {
		return nil
	}
	return strings.Split(string(lines[:len(lines)-1]), "\n")
}
