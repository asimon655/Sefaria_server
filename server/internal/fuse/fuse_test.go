package fuse

import (
	"math/rand/v2"
	"testing"
)

func TestNoFalseNegatives(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{1, 2, 3, 5, 10, 50, 100, 1000, 3000, 20000, 200000} {
		keys := make([]uint64, n)
		for i := range keys {
			keys[i] = r.Uint64()
		}
		f, err := New(keys)
		if err != nil {
			t.Fatalf("%d keys: %v", n, err)
		}
		for _, k := range keys {
			if !f.Contains(k) {
				t.Fatalf("%d keys: %x missing", n, k)
			}
		}
		if len(f.Fingerprints) != Size(f.SegmentLength, f.SegmentCount) {
			t.Fatalf("%d keys: %d bytes, want %d", n, len(f.Fingerprints), Size(f.SegmentLength, f.SegmentCount))
		}
		t.Logf("%7d keys: %8d bytes, %.1f bits a key", n, len(f.Fingerprints), float64(8*len(f.Fingerprints))/float64(n))
	}
}

func TestFalsePositives(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	keys := make([]uint64, 100000)
	for i := range keys {
		keys[i] = r.Uint64()
	}
	f, err := New(keys)
	if err != nil {
		t.Fatal(err)
	}
	const tries = 1000000
	fp := 0
	for range tries {
		if f.Contains(r.Uint64()) {
			fp++
		}
	}
	rate := float64(fp) / tries
	if rate < 0.003 || rate > 0.005 { // 1/256 = 0.0039
		t.Errorf("false positive rate %.4f", rate)
	}
	t.Logf("false positive rate %.4f%%", 100*rate)
}

func TestDuplicatesAndEmpty(t *testing.T) {
	f, err := New([]uint64{7, 7, 7, 9})
	if err != nil {
		t.Fatal(err)
	}
	if !f.Contains(7) || !f.Contains(9) {
		t.Error("lost a key")
	}
	e, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Contains(7) || len(e.Fingerprints) != 0 {
		t.Error("an empty filter holds nothing")
	}
}
