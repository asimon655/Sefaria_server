package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// eachDoc streams the documents of a mongodump .bson file.
// off is the byte offset of the document in the file.
func eachDoc(path string, fn func(off int64, doc bson.Raw) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var off int64
	for {
		var lenb [4]byte
		if _, err := io.ReadFull(r, lenb[:]); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		n := int(binary.LittleEndian.Uint32(lenb[:]))
		if n < 5 {
			return fmt.Errorf("%s: bad document length %d at %d", path, n, off)
		}
		doc := make([]byte, n)
		copy(doc, lenb[:])
		if _, err := io.ReadFull(r, doc[4:]); err != nil {
			return err
		}
		if err := fn(off, bson.Raw(doc)); err != nil {
			return err
		}
		off += int64(n)
	}
}

// readDocAt reads the single document starting at off.
func readDocAt(f *os.File, off int64) (bson.Raw, error) {
	var lenb [4]byte
	if _, err := f.ReadAt(lenb[:], off); err != nil {
		return nil, err
	}
	doc := make([]byte, binary.LittleEndian.Uint32(lenb[:]))
	if _, err := f.ReadAt(doc, off); err != nil {
		return nil, err
	}
	return bson.Raw(doc), nil
}
