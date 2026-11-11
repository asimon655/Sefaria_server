package search

import (
	"math"
	"slices"

	"sefaria/internal/assert"
)

// Ranking (server only, SERVER_SPEC §6.6): a verified hit's score adds up how
// each clause matched (its kind, idf and frequency, BM25-style with the
// segment's length), how close the clauses are, and a prior from the
// segment's links and whether its book is a text or a commentary, which
// multiply the rest.

// Weights are the ranking's knobs, tuned against testdata/queries.tsv.
type Weights struct {
	Kind  [3]float64 // by Kind: exact, prefix form, other form
	K1, B float64    // BM25 term-frequency saturation and length normalisation
	Prox  float64    // proximity bonus, as a share of the clauses' idf
	Prior float64    // score × (1 + Prior·log(1 + links))
	Text  float64    // score × Text for a text (not a commentary or targum)
}

var DefaultWeights = Weights{Kind: [3]float64{1, 0.85, 0.6}, K1: 1.2, B: 0.3, Prox: 0.5, Prior: 0.3, Text: 1.5}

// IDF is BM25's idf of a word found in df of n rows.
func IDF(n, df int) float64 {
	df = max(df, 1)
	return math.Log(1 + (float64(n)-float64(df)+0.5)/(float64(df)+0.5))
}

// Scored is what Score needs to know about a hit besides the match.
type Scored struct {
	Hit    Hit
	Tokens int // the segment's length in tokens
	Links  int
	Text   bool
}

// Score is the relevance of a hit for q; idf has one value per clause.
func Score(s Scored, q []Clause, idf []float64, avgLen float64, w Weights) float64 {
	assert.That(len(s.Hit.Clauses) == len(q) && len(idf) == len(q), "%d clauses, %d matched, %d idf values", len(q), len(s.Hit.Clauses), len(idf))
	assert.That(s.Tokens > 0 && s.Links >= 0, "a hit of %d tokens with %d links", s.Tokens, s.Links)
	norm := 1.0
	if avgLen > 0 {
		norm = 1 - w.B + w.B*float64(s.Tokens)/avgLen
	}
	var score, sumIDF float64
	for i, c := range s.Hit.Clauses {
		tf := float64(len(c.Pos))
		score += idf[i] * w.Kind[c.Kind] * tf * (w.K1 + 1) / (tf + w.K1*norm)
		sumIDF += idf[i]
	}
	if len(q) > 1 {
		lens := make([]int, len(q))
		ideal := 0
		for i, c := range q {
			lens[i] = len(c)
			ideal += len(c)
		}
		extra := max(0, Span(s.Hit, lens)-ideal)
		score += w.Prox * sumIDF / (1 + float64(extra))
	}
	// The priors multiply: added, they would weigh nothing next to a phrase's idf.
	score *= 1 + w.Prior*math.Log1p(float64(s.Links))
	if s.Text {
		score *= w.Text
	}
	return score
}

// Span is the length in tokens of the shortest stretch of the segment that
// holds an occurrence of every clause; lens are the clauses' lengths.
func Span(h Hit, lens []int) int {
	type occ struct{ start, end, clause int }
	var all []occ
	for i, c := range h.Clauses {
		for _, p := range c.Pos {
			all = append(all, occ{p, p + lens[i], i})
		}
	}
	slices.SortFunc(all, func(a, b occ) int { return a.start - b.start })
	need := len(h.Clauses)
	count := make([]int, need)
	have, best, lo := 0, math.MaxInt, 0
	for hi := range all {
		if count[all[hi].clause] == 0 {
			have++
		}
		count[all[hi].clause]++
		for have == need {
			end := 0
			for k := lo; k <= hi; k++ {
				end = max(end, all[k].end)
			}
			best = min(best, end-all[lo].start)
			count[all[lo].clause]--
			if count[all[lo].clause] == 0 {
				have--
			}
			lo++
		}
	}
	assert.That(best != math.MaxInt, "no stretch holds all %d clauses, though every one matched", need)
	return best
}
