package bookfile

import (
	"fmt"
	"math/rand"

	"github.com/klauspost/compress/dict"
)

// TrainDict builds a preset dictionary from samples of the library's text. Train
// it once and keep it: every book file depends on its dictionary, so a new one
// changes every file and turns an update into a full download.
func TrainDict(samples [][]byte) ([]byte, error) {
	d, err := dict.BuildRawDict(samples, dict.Options{MaxDictSize: DictSize, HashBytes: 6})
	if err != nil {
		return nil, err
	}
	if len(d) == 0 {
		return nil, fmt.Errorf("empty dictionary from %d samples", len(samples))
	}
	return d, nil
}

// Sample picks n pieces of up to size bytes from texts, at random but repeatably.
func Sample(texts [][]byte, n, size int) [][]byte {
	var nonEmpty [][]byte
	for _, t := range texts {
		if len(t) > 0 {
			nonEmpty = append(nonEmpty, t)
		}
	}
	if len(nonEmpty) == 0 {
		return nil
	}
	rng := rand.New(rand.NewSource(1))
	out := make([][]byte, 0, n)
	for range n {
		t := nonEmpty[rng.Intn(len(nonEmpty))]
		if len(t) <= size {
			out = append(out, t)
			continue
		}
		a := rng.Intn(len(t) - size)
		out = append(out, t[a:a+size])
	}
	return out
}
