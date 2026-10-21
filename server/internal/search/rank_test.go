package search

import "testing"

func TestSpan(t *testing.T) {
	h := Hit{Clauses: []ClauseHit{{Pos: []int{0, 9}}, {Pos: []int{5, 11}}}}
	if got := Span(h, []int{1, 1}); got != 3 { // 9..11
		t.Errorf("Span = %d, want 3", got)
	}
	h = Hit{Clauses: []ClauseHit{{Pos: []int{2}}, {Pos: []int{3}}}}
	if got := Span(h, []int{2, 1}); got != 2 { // a two-word phrase at 2 overlaps the word at 3
		t.Errorf("Span = %d, want 2", got)
	}
}

func TestScoreOrder(t *testing.T) {
	q := Expand(Parse("שבת קודש"), nil, Expansion{})
	idf := []float64{2, 3}
	hit := func(kind Kind, a, b int) Hit {
		return Hit{Clauses: []ClauseHit{{Kind: kind, Pos: []int{a}}, {Kind: Exact, Pos: []int{b}}}}
	}
	w := DefaultWeights
	adjacent := Score(Scored{Hit: hit(Exact, 3, 4), Tokens: 20}, q, idf, 20, w)
	apart := Score(Scored{Hit: hit(Exact, 0, 19), Tokens: 20}, q, idf, 20, w)
	prefixed := Score(Scored{Hit: hit(PrefixForm, 3, 4), Tokens: 20}, q, idf, 20, w)
	long := Score(Scored{Hit: hit(Exact, 3, 4), Tokens: 400}, q, idf, 20, w)
	linked := Score(Scored{Hit: hit(Exact, 3, 4), Tokens: 20, Links: 50}, q, idf, 20, w)
	if !(adjacent > apart && adjacent > prefixed && adjacent > long && linked > adjacent) {
		t.Errorf("adjacent %.2f apart %.2f prefixed %.2f long %.2f linked %.2f", adjacent, apart, prefixed, long, linked)
	}
}
