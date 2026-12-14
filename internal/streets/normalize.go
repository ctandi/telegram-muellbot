// Package streets checks what a user typed against the public street index
// (OpenPLZ / OpenStreetMap, PLAN.md §3.9) and compares street spellings.
package streets

import (
	"strings"
	"unicode"
)

// Key reduces a street name to a form that is the same for all common spellings:
//
//	"Musterstraße" = "Musterstrasse" = "Musterstr." = "Muster-Str." = "Muster Str"
//
// It is used for matching the user's input against the index AND for matching the
// index spelling against a provider's spelling (aha writes "Musterstr.").
// Umlauts become ae/oe/ue (the standard transliteration); typed-without-dots
// variants ("Muhlenweg") are handled by the fuzzy matching, not here.
func Key(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// "St. Petersburger Weg" -> "sankt ...": only at the very start, only with the dot
	// or a following space, so "Stuttgarter Str." is untouched.
	if strings.HasPrefix(s, "st.") {
		s = "sankt" + s[3:]
	} else if strings.HasPrefix(s, "st ") {
		s = "sankt" + s[2:]
	}
	var b strings.Builder
	for _, r := range s {
		switch r {
		case 'ä':
			b.WriteString("ae")
		case 'ö':
			b.WriteString("oe")
		case 'ü':
			b.WriteString("ue")
		case 'ß':
			b.WriteString("ss")
		case 'é', 'è', 'ê':
			b.WriteRune('e')
		default:
			// Spaces, dots, hyphens and other punctuation carry no meaning for matching.
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
	}
	k := b.String()
	// Endings. "st" alone is NOT shortened: it is a real word ending ("Forst", "Obst").
	// An English "Muster St" is caught in KeyLoose via the token form instead.
	for _, e := range []string{"strasse", "street"} {
		if strings.HasSuffix(k, e) && len(k) > len(e) {
			return k[:len(k)-len(e)] + "str"
		}
	}
	if strings.HasSuffix(k, "platz") && len(k) > len("platz") {
		return k[:len(k)-len("platz")] + "pl"
	}
	return k
}
