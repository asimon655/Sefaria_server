package search

import (
	"strings"
	"testing"
)

var benchSeg = strings.Repeat(`וְהַנָּחָשׁ֙ הָיָ֣ה עָר֔וּם מִכֹּל֙ חַיַּ֣ת הַשָּׂדֶ֔ה <b>אֲשֶׁ֥ר</b> עָשָׂ֖ה יְהֹוָ֣ה אֱלֹהִ֑ים וַיֹּ֙אמֶר֙ אֶל־הָ֣אִשָּׁ֔ה אַ֚ף כִּֽי־אָמַ֣ר אֱלֹהִ֔ים `, 20)

func BenchmarkTokens(b *testing.B) {
	b.SetBytes(int64(len(benchSeg)))
	for b.Loop() {
		Tokens(benchSeg)
	}
}

func BenchmarkMatch(b *testing.B) {
	f := &Forms{Words: map[string]*FormEntry{"אמר": {Prefix: []string{"ואמר", "שאמר", "דאמר", "לאמר", "כשאמר"}}}}
	q := Expand(Parse("אמר אלהים"), f, Expansion{})
	toks := Tokens(benchSeg)
	for b.Loop() {
		Match(toks, q)
	}
}
