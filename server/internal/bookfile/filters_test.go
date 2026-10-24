package bookfile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
)

// testSets makes n books; book i holds the words "w<i>-<j>" for j < 50*(i%7)
// (so some are empty) and the common word "ab".
func testSets(n int) ([]FilterSet, [][]string) {
	sets := make([]FilterSet, n)
	words := make([][]string, n)
	for i := range sets {
		words[i] = []string{"ab"}
		for j := range 50 * (i % 7) {
			words[i] = append(words[i], fmt.Sprintf("w%d-%d", i, j))
		}
		sum := sha256.Sum256([]byte{byte(i), byte(i >> 8)})
		sets[i].SFB = hex.EncodeToString(sum[:]) + ".sfb"
		for _, w := range words[i] {
			sets[i].Words = append(sets[i].Words, Hash(w))
		}
	}
	return sets, words
}

func TestFiltersRoundTrip(t *testing.T) {
	const books = 23
	sets, words := testSets(books)
	for _, group := range []int{0, 1, 5, 23, 100} {
		var buf bytes.Buffer
		if err := WriteFilters(&buf, sets, group); err != nil {
			t.Fatal(err)
		}
		fs, err := OpenFilters(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		wantGroups := 0
		if group > 0 {
			wantGroups = (books + group - 1) / group
		}
		if len(fs.Books) != books || len(fs.Groups) != wantGroups || fs.Group != group {
			t.Fatalf("group %d: %d books, %d groups", group, len(fs.Books), len(fs.Groups))
		}
		for i := range books {
			if fs.SFB[i] != sets[i].SFB {
				t.Fatalf("book %d: %s, want %s", i, fs.SFB[i], sets[i].SFB)
			}
			for _, w := range words[i] {
				if !fs.Books[i].Contains(Hash(w)) {
					t.Fatalf("book %d lost %q", i, w)
				}
				if group > 0 && !fs.Groups[i/group].Contains(Hash(w)) {
					t.Fatalf("group of book %d lost %q", i, w)
				}
			}
		}
		// Another book's words: about 1 in 256 passes.
		passed, tried := 0, 0
		for i := range books {
			for _, w := range words[(i+1)%books][1:] {
				tried++
				if fs.Books[i].Contains(Hash(w)) {
					passed++
				}
			}
		}
		if passed*100 > tried {
			t.Errorf("group %d: %d of %d absent words passed", group, passed, tried)
		}
	}
}

func TestOpenFiltersRejects(t *testing.T) {
	sets, _ := testSets(3)
	var buf bytes.Buffer
	if err := WriteFilters(&buf, sets, 2); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	for name, bad := range map[string][]byte{
		"magic":     append([]byte("XXXX"), b[4:]...),
		"truncated": b[:len(b)-1],
		"no table":  b[:filtersHeader+10],
	} {
		if _, err := OpenFilters(bad); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
}
