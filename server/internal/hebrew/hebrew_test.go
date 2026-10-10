package hebrew

import "testing"

func TestGematria(t *testing.T) {
	for n, want := range map[int]string{1: "א", 10: "י", 15: "טו", 16: "טז", 17: "יז", 99: "צט", 100: "ק", 115: "קטו", 400: "ת", 499: "תצט", 613: "תריג", 800: "תת"} {
		if got := Gematria(n); got != want {
			t.Errorf("Gematria(%d) = %q, want %q", n, got, want)
		}
		if got, ok := ParseGematria(want); !ok || got != n {
			t.Errorf("ParseGematria(%q) = %d, %v", want, got, ok)
		}
	}
	if n, ok := ParseGematria(`תרי"ג`); !ok || n != 613 {
		t.Errorf("with gershayim: %d %v", n, ok)
	}
	if _, ok := ParseGematria("12"); ok {
		t.Error("digits must not parse as gematria")
	}
}

func TestNormalizeTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Shulchan_Arukh,_Orach_Chayim": "shulchan arukh, orach chayim",
		"  Genesis   1:1 ":             "genesis 1:1",
		"בְּרֵאשִׁית":                  "בראשית",
		"רש״י על בראשית":               `רש"י על בראשית`,
	} {
		if got := NormalizeTitle(in); got != want {
			t.Errorf("NormalizeTitle(%q) = %q, want %q", in, got, want)
		}
	}
}
