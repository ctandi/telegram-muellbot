package streets

import "testing"

func TestParseInput(t *testing.T) {
	tests := []struct {
		in             string
		street, number string
		suffix         string
	}{
		{"Lister Meile 12", "Lister Meile", "12", ""},
		{"Lister Meile 12a", "Lister Meile", "12", "a"},
		{"Lister Meile 12 A", "Lister Meile", "12", "a"},
		{"  Lister   Meile   12  ", "Lister Meile", "12", ""},
		{"Musterstr.20", "Musterstr.", "20", ""},
		{"Musterstr., 20", "Musterstr.", "20", ""},
		{"Musterstr. Nr. 20", "Musterstr.", "20", ""},
		{"Musterstraße Hausnummer 20b", "Musterstraße", "20", "b"},
		{"12 Lister Meile", "Lister Meile", "12", ""},
		{"20a Musterstr.", "Musterstr.", "20", "a"},
		{"20 a Musterstr.", "Musterstr.", "20", "a"},
		{"3 Am Markt", "Am Markt", "3", ""},
		{"Musterstr. 20-22", "Musterstr.", "20", ""},
		{"Musterstr. 20 - 22", "Musterstr.", "20", ""},
		{"Musterstr. 20/22", "Musterstr.", "20", ""},
		{"Musterstr. 20a-22b", "Musterstr.", "20", "a"},
		// No number: the whole text is the street.
		{"Lister Meile", "Lister Meile", "", ""},
		{"Am Markt", "Am Markt", "", ""},
		{"Straße des 17. Juni", "Straße des 17. Juni", "", ""},
		{"Straße des 17. Juni 5", "Straße des 17. Juni", "5", ""},
		// A street that merely contains "no" or "nr" letters keeps them.
		{"Bonr 5", "Bonr", "5", ""},
		{"Nordring 7", "Nordring", "7", ""},
		{"", "", "", ""},
		{"12", "12", "", ""},
	}
	for _, tc := range tests {
		street, number, suffix := ParseInput(tc.in)
		if street != tc.street || number != tc.number || suffix != tc.suffix {
			t.Errorf("ParseInput(%q) = (%q, %q, %q), want (%q, %q, %q)", tc.in, street, number, suffix, tc.street, tc.number, tc.suffix)
		}
	}
}
