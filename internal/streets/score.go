package streets

import (
	"slices"
	"strings"
)

// variant is one normalized spelling of a street name, with everything the scorer needs
// precomputed. Computing this once per street at load time (and once per query) keeps a
// match against a whole postal code well below a millisecond.
type variant struct {
	key   string
	runes []rune
	tri   []uint32 // sorted, unique trigram hashes
	phon  string   // Kölner Phonetik
}

// prepared is a name in both umlaut variants (PLAN.md §3.9): "Mühlenweg" is stored as
// "muehlenweg" (ae/oe/ue, the official transliteration) AND as "muhlenweg" (what people
// type on a keyboard without umlauts or when they just drop the dots).
type prepared struct {
	v    [2]variant
	same bool // both variants are identical (no umlauts): the second comparison is skipped
}

// looseReplacer turns umlauts into their bare vowel, the second spelling variant.
var looseReplacer = strings.NewReplacer("ä", "a", "ö", "o", "ü", "u", "Ä", "a", "Ö", "o", "Ü", "u")

// LooseKey is Key with umlauts reduced to the bare vowel ("Mühlenweg" -> "muhlenweg")
// instead of ae/oe/ue. Together, Key and LooseKey cover the two ways people write
// umlauts without the dots.
func LooseKey(s string) string {
	return Key(looseReplacer.Replace(s))
}

func newVariant(key string) variant {
	return variant{key: key, runes: []rune(key), tri: trigrams(key), phon: colognePhonetic(key)}
}

func prepare(name string) prepared {
	ae, loose := Key(name), LooseKey(name)
	p := prepared{v: [2]variant{newVariant(ae), {}}, same: ae == loose}
	if p.same {
		p.v[1] = p.v[0]
	} else {
		p.v[1] = newVariant(loose)
	}
	return p
}

// trigrams returns the set of 3-character windows of the key, with a start and end
// marker so short names still produce something comparable.
func trigrams(key string) []uint32 {
	r := make([]rune, 0, len(key)+2)
	r = append(r, '^')
	r = append(r, []rune(key)...)
	r = append(r, '$')
	if len(r) < 3 {
		return nil
	}
	out := make([]uint32, 0, len(r)-2)
	for i := 0; i+2 < len(r); i++ {
		out = append(out, (uint32(r[i])*31+uint32(r[i+1]))*31+uint32(r[i+2]))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// jaccard is |A ∩ B| / |A ∪ B| for two sorted unique slices.
func jaccard(a, b []uint32) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	i, j, inter := 0, 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			inter++
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

// jaroWinkler is the classic string similarity that rewards a shared beginning, which
// suits street names: typos are rarely in the first letters. Result 0..1.
func jaroWinkler(a, b []rune) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if slices.Equal(a, b) {
		return 1
	}
	window := max(len(a), len(b))/2 - 1
	if window < 0 {
		window = 0
	}
	// Small stack buffers: street names are short, so this normally allocates nothing.
	var abuf, bbuf [64]bool
	am, bm := abuf[:min(len(a), len(abuf))], bbuf[:min(len(b), len(bbuf))]
	if len(a) > len(abuf) {
		am = make([]bool, len(a))
	}
	if len(b) > len(bbuf) {
		bm = make([]bool, len(b))
	}
	matches := 0
	for i := range a {
		lo, hi := max(0, i-window), min(len(b)-1, i+window)
		for j := lo; j <= hi; j++ {
			if !bm[j] && a[i] == b[j] {
				am[i], bm[j] = true, true
				matches++
				break
			}
		}
	}
	if matches == 0 {
		return 0
	}
	// Transpositions: matched characters that appear in a different order.
	trans, k := 0, 0
	for i := range a {
		if !am[i] {
			continue
		}
		for !bm[k] {
			k++
		}
		if a[i] != b[k] {
			trans++
		}
		k++
	}
	m := float64(matches)
	jaro := (m/float64(len(a)) + m/float64(len(b)) + (m-float64(trans)/2)/m) / 3
	if jaro < 0.7 {
		return jaro
	}
	prefix := 0
	for prefix < min(4, len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	return jaro + float64(prefix)*0.1*(1-jaro)
}

// Scoring weights. They were tuned on the real index (Hannover region, 13,143 entries):
//   - 17,516 generated typos (a letter deleted, doubled, replaced or swapped) of real
//     streets: 99.5% have the right street as the first suggestion.
//   - 3,000 random letter strings searched in all of Hannover: 2 produced a suggestion.
//
// See TestTuning in match_test.go, which keeps these numbers from drifting.
const (
	phoneticBonus = 0.05 // same Kölner Phonetik code (PLAN.md suggests 0.10: see below)
	prefixBonus   = 0.05 // the street starts with what the user typed
	minPrefixLen  = 4    // shorter prefixes ("am", "in") would match hundreds of streets
	maxInexact    = 0.99 // only a real key match may score 1.0
	minFuzzyLen   = 3    // shorter input ("am") must match exactly: fuzzy matching is just noise
	// Jaro-Winkler alone is too generous for short strings (a random "elxsfs" scores 0.76
	// against "Elisenstr."), and every street ending in "str" shares a few trigrams. A real
	// typo keeps at least a quarter of the trigrams; below that Jaro-Winkler is capped.
	minTrigram = 0.25
	cappedJW   = 0.6
)

// With +0.10 (the PLAN.md starting value) the phonetic bonus too often lifted a
// different street that merely sounds alike above the right one ("Branstr." preferred
// "Brandstr." to "Braunstr."). At +0.05 it still breaks ties between spellings that
// sound alike, without outvoting the letters.

// scorePair scores one query variant against one street variant.
func scorePair(q, s *variant) (score float64, exact bool) {
	if q.key == s.key {
		return 1, true
	}
	if len(q.runes) < minFuzzyLen {
		return 0, false
	}
	jc := jaccard(q.tri, s.tri)
	jw := jaroWinkler(q.runes, s.runes)
	if jc < minTrigram {
		jw = min(jw, cappedJW)
	}
	base := max(jw, jc)
	if q.phon != "" && q.phon == s.phon {
		base += phoneticBonus
	}
	if len(q.runes) >= minPrefixLen && strings.HasPrefix(s.key, q.key) {
		base += prefixBonus
	}
	return min(base, maxInexact), false
}

// score compares a query with a street. The two umlaut variants are only paired with
// their own kind (ae with ae, bare with bare); the better pair wins. exactAE is true for a
// key match in the official (ae/oe/ue) spelling, exactLoose for a match only in the
// bare-vowel spelling.
func score(q, s *prepared) (best float64, exactAE, exactLoose bool) {
	best, exactAE = scorePair(&q.v[0], &s.v[0])
	if q.same && s.same {
		return best, exactAE, false
	}
	b2, e2 := scorePair(&q.v[1], &s.v[1])
	if e2 && !exactAE {
		exactLoose = true
	}
	return max(best, b2), exactAE, exactLoose
}
