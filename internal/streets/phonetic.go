package streets

import "strings"

// colognePhonetic computes the Kölner Phonetik code (Hans Joachim Postel, 1969) of a
// normalized key. It is the German counterpart of Soundex: "Maier", "Meyer" and "Mayr"
// all become "67". We use it as a bonus so that spellings which only SOUND alike
// ("Goethe" / "Göte", "Schmidt" / "Schmitt") are still suggested.
//
// The key from Key() already holds ae/oe/ue instead of umlauts, so only plain a-z needs
// handling. Digits and any other character are ignored.
func colognePhonetic(key string) string {
	letters := make([]byte, 0, len(key))
	for _, r := range key {
		if r >= 'a' && r <= 'z' {
			letters = append(letters, byte(r))
		}
	}
	at := func(i int) byte {
		if i < 0 || i >= len(letters) {
			return 0
		}
		return letters[i]
	}

	var codes []byte
	for i, c := range letters {
		prev, next := at(i-1), at(i+1)
		var code string
		switch c {
		case 'a', 'e', 'i', 'j', 'o', 'u', 'y':
			code = "0"
		case 'h':
			code = "" // silent
		case 'b':
			code = "1"
		case 'p':
			if next == 'h' {
				code = "3"
			} else {
				code = "1"
			}
		case 'd', 't':
			if next == 'c' || next == 's' || next == 'z' {
				code = "8"
			} else {
				code = "2"
			}
		case 'f', 'v', 'w':
			code = "3"
		case 'g', 'k', 'q':
			code = "4"
		case 'c':
			if i == 0 {
				if strings.IndexByte("ahkloqrux", next) >= 0 && next != 0 {
					code = "4"
				} else {
					code = "8"
				}
			} else if prev == 's' || prev == 'z' {
				code = "8"
			} else if strings.IndexByte("ahkoqux", next) >= 0 && next != 0 {
				code = "4"
			} else {
				code = "8"
			}
		case 'x':
			if prev == 'c' || prev == 'k' || prev == 'q' {
				code = "8"
			} else {
				code = "48"
			}
		case 'l':
			code = "5"
		case 'm', 'n':
			code = "6"
		case 'r':
			code = "7"
		case 's', 'z':
			code = "8"
		}
		for j := 0; j < len(code); j++ {
			codes = append(codes, code[j])
		}
	}

	// Collapse repeated codes first, then drop the zeros (vowels) except at the start:
	// that order is part of the algorithm.
	out := make([]byte, 0, len(codes))
	var last byte
	for _, c := range codes {
		if c == last {
			continue
		}
		last = c
		out = append(out, c)
	}
	res := make([]byte, 0, len(out))
	for i, c := range out {
		if c == '0' && i > 0 {
			continue
		}
		res = append(res, c)
	}
	return string(res)
}
