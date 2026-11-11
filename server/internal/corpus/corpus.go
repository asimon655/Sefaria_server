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

	"sefaria/internal/assert"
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

// OpenCurrent opens the build that the symlink <root>/CURRENT points to.
func OpenCurrent(root string) (*Corpus, error) {
	dir, err := filepath.EvalSymlinks(filepath.Join(root, "CURRENT"))
	if err != nil {
		return nil, err
	}
	return Open(dir)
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
	assert.That(v != nil, "no version to read slots [%d, %d) of", start, end)
	assert.That(0 <= start && start <= end, "slots [%d, %d) of version %d", start, end, v.ID)
	assert.That((v.OffIndex+int64(end))*4+4 <= int64(len(c.offsets)), "slot %d of version %d is past offsets.bin", end, v.ID)
	a, b := c.offset(v, start), c.offset(v, end)
	assert.That(a <= b && b <= int64(len(c.text)), "version %d slots [%d, %d): text.txt[%d:%d] of %d bytes", v.ID, start, end, a, b, len(c.text))
	lines := c.text[a:b]
	assert.That(len(lines) == 0 || lines[len(lines)-1] == '\n', "version %d slots [%d, %d) don't end at a line end", v.ID, start, end)
	return lines
}

// Segments returns the segments of slots [start, end) of version v.
func (c *Corpus) Segments(v *catalog.Version, start, end int) []string {
	lines := c.Lines(v, start, end)
	if len(lines) == 0 {
		return nil
	}
	segs := strings.Split(string(lines[:len(lines)-1]), "\n")
	assert.That(len(segs) == end-start, "version %d slots [%d, %d): %d lines", v.ID, start, end, len(segs))
	return segs
}
