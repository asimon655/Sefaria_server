package corpus

import (
	"bufio"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"

	"sefaria/internal/assert"
	"sefaria/internal/catalog"
)

// Writer writes text.txt and offsets.bin. Add versions in the order they
// should be laid out on disk; lines must not contain '\n'.
type Writer struct {
	tf, of   *os.File
	tw, ow   *bufio.Writer
	pos, off int64
}

func NewWriter(dir string) (*Writer, error) {
	tf, err := os.Create(filepath.Join(dir, "text.txt"))
	if err != nil {
		return nil, err
	}
	of, err := os.Create(filepath.Join(dir, "offsets.bin"))
	if err != nil {
		tf.Close()
		return nil, err
	}
	return &Writer{tf: tf, of: of, tw: bufio.NewWriterSize(tf, 4<<20), ow: bufio.NewWriterSize(of, 1<<20)}, nil
}

// Add writes one version (one line per slot) and sets v.Base and v.OffIndex.
func (w *Writer) Add(v *catalog.Version, lines []string) {
	v.Base, v.OffIndex = w.pos, w.off
	var buf [4]byte
	var rel uint32
	for _, line := range lines {
		assert.That(!strings.Contains(line, "\n"), "a segment of version %q holds a line break: it would shift every slot after it", v.Title)
		assert.That(uint64(rel)+uint64(len(line))+1 <= math.MaxUint32, "version %q is over 4 GB: its offsets are uint32", v.Title)
		binary.LittleEndian.PutUint32(buf[:], rel)
		w.ow.Write(buf[:])
		w.tw.WriteString(line)
		w.tw.WriteByte('\n')
		rel += uint32(len(line) + 1)
	}
	binary.LittleEndian.PutUint32(buf[:], rel)
	w.ow.Write(buf[:])
	w.pos += int64(rel)
	w.off += int64(len(lines) + 1)
}

func (w *Writer) Close() error {
	err1, err2 := w.tw.Flush(), w.ow.Flush()
	err3, err4 := w.tf.Close(), w.of.Close()
	for _, err := range []error{err1, err2, err3, err4} {
		if err != nil {
			return err
		}
	}
	return nil
}
