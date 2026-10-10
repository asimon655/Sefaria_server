package catalog

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestShapeRangeAndPath(t *testing.T) {
	// depth 3: [[3,4], null, [2]]
	s := &Shape{Sub: []*Shape{{Sub: []*Shape{{N: 3}, {N: 4}}}, nil, {Sub: []*Shape{{N: 2}}}}}
	if s.Finalize() != 9 {
		t.Fatalf("size = %d", s.Size)
	}
	for _, tc := range []struct {
		path       []int
		start, end int
	}{{nil, 0, 9}, {[]int{0}, 0, 7}, {[]int{0, 1}, 3, 7}, {[]int{0, 1, 2}, 5, 6}, {[]int{2, 0, 1}, 8, 9}} {
		a, b, err := s.Range(tc.path)
		if err != nil || a != tc.start || b != tc.end {
			t.Errorf("Range(%v) = %d,%d,%v want %d,%d", tc.path, a, b, err, tc.start, tc.end)
		}
	}
	for _, p := range [][]int{{3}, {1}, {1, 0}, {0, 2}} {
		if _, _, err := s.Range(p); err != ErrOutOfRange {
			t.Errorf("Range(%v): want out of range, got %v", p, err)
		}
	}
	for slot, want := range [][]int{{0, 0, 0}, {0, 0, 1}, {0, 0, 2}, {0, 1, 0}, {0, 1, 1}, {0, 1, 2}, {0, 1, 3}, {2, 0, 0}, {2, 0, 1}} {
		if got := s.Path(slot); !slices.Equal(got, want) {
			t.Errorf("Path(%d) = %v want %v", slot, got, want)
		}
	}
}

func TestShapeMergeAndJSON(t *testing.T) {
	a := &Shape{Sub: []*Shape{{N: 3}, {N: 1}}}
	b := &Shape{Sub: []*Shape{{N: 2}, nil, {N: 5}}}
	m := Merge(a, b)
	out, _ := json.Marshal(m)
	if string(out) != "[3,1,5]" {
		t.Fatalf("merged = %s", out)
	}
	var back Shape
	if err := json.Unmarshal([]byte("[3,null,[1,2]]"), &back); err != nil {
		t.Fatal(err)
	}
	if back.Finalize() != 6 || back.Sub[1] != nil {
		t.Errorf("decoded size = %d", back.Size)
	}
}
