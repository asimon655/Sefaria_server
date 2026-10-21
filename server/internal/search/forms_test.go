package search

import (
	"bytes"
	"reflect"
	"testing"
)

// Readings shaped like the dump's: weights are ref counts.
func testReadings() Readings {
	r := Readings{}
	r.Add("שבת", "שבת", 300)
	r.Add("שבת", "ישב", 20)
	r.Add("בשבת", "שבת", 120)
	r.Add("השבת", "שבת", 50)
	r.Add("משה", "משה", 2994) // מֹשֶׁה
	r.Add("משה", "שה", 2)     // מִשֶּׂה, "from a lamb"
	r.Add("שה", "שה", 40)
	r.Add("השה", "שה", 26)
	r.Add("הנ", "הנ", 900)
	r.Add("כהנ", "כהנ", 5785)
	r.Add("שהנ", "הנ", 2640)
	r.Add("דבר", "דבר", 500)
	r.Add("הדבר", "דבר", 2604)
	r.Add("מדבר", "מדבר", 1960) // desert
	r.Add("מדבר", "דבר", 846)   // speaking
	r.Add("אמר", "אמר", 700)
	r.Add("אומר", "אמר", 290)
	r.Add("ואמר", "אמר", 250)
	r.Add("ויאמר", "אמר", 900)
	r.Add("נעלמ", "עלמ", 3) // not in the corpus
	return r
}

func TestBuildForms(t *testing.T) {
	inCorpus := func(w string) bool { return w != "נעלמ" }
	f := BuildForms(testReadings(), inCorpus)
	cases := []struct {
		q    string
		want []string
	}{
		{"שבת", []string{"בשבת", "השבת"}},
		{"שה", []string{"השה"}},   // not משה
		{"הנ", []string{"שהנ"}},   // not כהן
		{"דבר", []string{"הדבר"}}, // not מדבר: only 30% of it reads as דבר
		{"אמר", []string{"ואמר"}}, // ויאמר and אומר are other forms, not prefix forms
		{"משה", nil},
	}
	for _, c := range cases {
		var got []string
		if e := f.Words[c.q]; e != nil {
			got = e.Prefix
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("prefix forms of %s = %v, want %v", c.q, got, c.want)
		}
	}
	if got := SortedForms(f.Expand("אמר", true)); !reflect.DeepEqual(got, []string{"אומר", "ואמר", "ויאמר"}) {
		t.Errorf("all forms of אמר = %v", got)
	}
	if got := f.Expand("אמר", false); !reflect.DeepEqual(got, map[string]string{"ואמר": "prefix"}) {
		t.Errorf("Expand(אמר) = %v", got)
	}
	if got := f.Expand("לא ידוע", true); len(got) != 0 {
		t.Errorf("unknown word expands to %v", got)
	}

	var buf bytes.Buffer
	if err := f.WriteTSV(&buf); err != nil {
		t.Fatal(err)
	}
	back, err := ReadForms(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Expand("אמר", true), f.Expand("אמר", true)) || !reflect.DeepEqual(back.Words["שבת"], f.Words["שבת"]) {
		t.Errorf("TSV round trip changed the table")
	}
}

func TestHeadword(t *testing.T) {
	for in, want := range map[string]string{
		"שַׁבָּת ᴵᴵ": "שבת",
		"אָמַר II":   "אמר",
		"שָׁת²":      "שת",
		"בֵּית אֵל":  "בית_אל",
	} {
		if got := Headword(in); got != want {
			t.Errorf("Headword(%q) = %q, want %q", in, got, want)
		}
	}
}
