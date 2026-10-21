package bookfile

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
)

func TestIndexRoundTrip(t *testing.T) {
	// 3000 slots in blocks of 7 slots; word wN appears in slots N, N+500, and
	// every slot holds the common word "ab".
	var lines bytes.Buffer
	const slots = 3000
	for s := range slots {
		fmt.Fprintf(&lines, "ab w%d w%d\n", s, (s+2500)%slots)
	}
	h := Header{Book: "Test", Texts: []Text{{Lang: "he", Slots: slots}}}
	for s := 0; s < slots; s += 7 {
		h.Texts[0].Blocks = append(h.Texts[0].Blocks, [3]int64{int64(s), 0, 0})
	}
	var buf bytes.Buffer
	if err := WriteIndex(&buf, h, "x.sfb", func(string) []byte { return lines.Bytes() }); err != nil {
		t.Fatal(err)
	}
	ix, err := OpenIndex(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.Header.Texts[0]; got.Words < slots-20 || got.Bits != 20 { // a few of 3001 words collide in 20 bits
		t.Fatalf("header %+v", got)
	}
	for n := range slots {
		want := []int{n / 7, ((n + 500) % slots) / 7}
		slices.Sort(want)
		want = slices.Compact(want)
		got := ix.Blocks("he", fmt.Sprintf("w%d", n))
		// A collision may add blocks; it never loses one.
		for _, b := range want {
			if !slices.Contains(got, b) {
				t.Fatalf("w%d: blocks %v, want %v", n, got, want)
			}
		}
	}
	if got := ix.Blocks("he", "ab"); len(got) != len(h.Texts[0].Blocks) {
		t.Errorf("ab: %d blocks", len(got))
	}
	false := 0
	for n := range 10000 {
		if ix.Blocks("he", fmt.Sprintf("absent%d", n)) != nil {
			false++
		}
	}
	if false > 100 { // expect about 10000/256
		t.Errorf("%d false matches in 10000 lookups", false)
	}
	if ix.Blocks("en", "ab") != nil {
		t.Error("a language the book lacks")
	}
	t.Logf("%d words in %d bytes (%.1f bits a word with postings), %d false matches in 10000",
		ix.Header.Texts[0].Words, buf.Len(), float64(buf.Len()*8)/float64(ix.Header.Texts[0].Words), false)
}
