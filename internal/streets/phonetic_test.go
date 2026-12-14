package streets

import "testing"

func TestColognePhonetic(t *testing.T) {
	// Reference values from the description of the algorithm (German Wikipedia).
	tests := map[string]string{
		"muellerluedenscheidt": "65752682",
		"wikipedia":            "3412",
		"breschnew":            "17863",
		"meyer":                "67",
		"maier":                "67",
		"mayr":                 "67",
		"schmidt":              "862",
		"schmitt":              "862",
		"goethe":               "42",
		"":                     "",
		"123":                  "",
	}
	for in, want := range tests {
		if got := colognePhonetic(in); got != want {
			t.Errorf("colognePhonetic(%q) = %q, want %q", in, got, want)
		}
	}
}
