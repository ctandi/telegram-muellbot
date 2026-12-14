package streets

import (
	"regexp"
	"strings"
)

// The patterns are tried in this order. Both accept a house number range ("20-22" or
// "20/22") and a one-letter suffix ("20a", "20 a"); of a range only the first number is
// kept, because a provider needs one concrete house.
const numPart = `(\d{1,4})\s*([A-Za-z])?(?:\s*[-/–]\s*\d{1,4}\s*[A-Za-z]?)?`

// A "Nr." / "Hausnummer" word in front of the number is removed first so it does not end
// up in the street name. It must start a word, otherwise "Bonr 5" would lose its "nr".
var nrWord = regexp.MustCompile(`(?i)(^|[\s,])(?:hausnummer|hausnr|nr)\.?\s*(\d)`)

var (
	// "Lister Meile 12", "Lister Meile 12a", "Lister Meile 12 a", "Lister Meile 12-14", "Lister Meile.12"
	numberLast = regexp.MustCompile(`^(.*?[^\s,\d])[\s,]*` + numPart + `$`)
	// "12 Lister Meile", "12a Lister Meile", "12 a Lister Meile"
	numberFirst = regexp.MustCompile(`^` + numPart + `[\s,]+(.*\S)$`)
)

// ParseInput splits what the user typed into street, house number and suffix. The number
// can come last (German: "Lister Meile 12a") or first (English: "12a Lister Meile").
// Without a house number, number and suffix are empty and the street is the whole text:
// the bot then asks for the number after the street is confirmed.
//
// The suffix is lower-case. A range "20-22" gives number "20".
func ParseInput(s string) (street, number, suffix string) {
	s = strings.Join(strings.Fields(s), " ")
	s = nrWord.ReplaceAllString(s, "$1$2")
	if m := numberLast.FindStringSubmatch(s); m != nil {
		return cleanStreet(m[1]), m[2], strings.ToLower(m[3])
	}
	if m := numberFirst.FindStringSubmatch(s); m != nil {
		return cleanStreet(m[3]), m[1], strings.ToLower(m[2])
	}
	return cleanStreet(s), "", ""
}

// cleanStreet removes separators that were left over from splitting off the number.
func cleanStreet(s string) string {
	return strings.Trim(s, " ,;")
}
