package main

import "testing"

func TestStripFootnotes(t *testing.T) {
	for in, want := range map[string]string{
		`וַיֹּאמֶר<sup class="footnote-marker">*</sup><i class="footnote">כתיב ויאמר</i> אֱלֹהִים`:                                          `וַיֹּאמֶר אֱלֹהִים`,
		`a<sup class="footnote-marker">1</sup><i class="footnote">see <i>Rashi</i> there</i> b`:                                             `a b`,
		`two<sup class="footnote-marker">1</sup><i class="footnote">x</i> and<sup class="footnote-marker">2</sup><i class="footnote">y</i>`: `two and`,
		`no notes <i>here</i>`: `no notes <i>here</i>`,
		`text<i class="footnote">a note with <i>its own</i> italics, never closed`: `text`,
		`marker<sup class="footnote-marker">1 never closed`:                        `marker<sup class="footnote-marker">1 never closed`,
		"line\nbreak": "line<br>break",
		`כנשואים<sup class="footnote-marker">2</SUP>, ולאחר`:                           `כנשואים, ולאחר`,
		`AZAZEL.<sup>16</sup><i class="FOOTNOTE">A CLIFF.</i> next`:                    `AZAZEL. next`,
		`who know<sup class="endFootnote">-a</sup> good and bad`:                       `who know good and bad`,
		`א. <sup>*)</sup><i class='“footnote"'> הערה</i> ב`:                            `א.  ב`,
		`x<sup class="“footnote-marker”">89</sup><i class="“footnote”">(89) see</i> y`: `x y`,
		`laws.<i class="footnote>[R. Salanter’s footnote:] I served</i> More`:          `laws. More`,
		`Festival.<sup>191</sup><i class=""footnote"">BT Pesachim 6a</i> The`:          `Festival. The`,
		`x<sup>2</sup> squared, and in a footnote, <i>see</i> there`:                   `x<sup>2</sup> squared, and in a footnote, <i>see</i> there`,
	} {
		if got := normalize(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
