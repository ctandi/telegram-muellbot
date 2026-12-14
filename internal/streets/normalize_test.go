package streets

import "testing"

func TestKeyTreatsSpellingVariantsAsEqual(t *testing.T) {
	groups := [][]string{
		{"Musterstraße", "Musterstrasse", "Musterstr.", "Musterstr", "Muster-Str.", "muster strasse", "MUSTERSTR"},
		{"Mühlenweg", "Muehlenweg", "Mühlen-Weg"},
		{"Lister Meile", "lister meile", "Lister  Meile"},
		{"St. Petersburger Weg", "Sankt Petersburger Weg", "St Petersburger Weg"},
		{"Goetheplatz", "Goethepl.", "Goethe-Platz"},
	}
	for _, g := range groups {
		want := Key(g[0])
		for _, s := range g[1:] {
			if got := Key(s); got != want {
				t.Errorf("Key(%q) = %q, want %q (same as %q)", s, got, want, g[0])
			}
		}
	}
}

func TestKeyKeepsDifferentStreetsApart(t *testing.T) {
	pairs := [][2]string{
		{"Musterstraße", "Musterweg"},
		{"Stuttgarter Straße", "Sankt Straße"},
		{"Forst", "For"},
		{"Am Markt", "Am Marktplatz"},
	}
	for _, p := range pairs {
		if Key(p[0]) == Key(p[1]) {
			t.Errorf("Key(%q) == Key(%q) = %q, but they are different streets", p[0], p[1], Key(p[0]))
		}
	}
}
