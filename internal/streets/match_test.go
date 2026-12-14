package streets

import (
	"math/rand"
	"strings"
	"testing"
)

// The corpus below uses real streets from the generated index (Hannover). If a refresh of
// the data (make coverage-data) removes one of them, the test names the street that is
// missing instead of failing mysteriously.

var hannover = []string{"03241001"}

func loadIndex(t testing.TB) *Index {
	t.Helper()
	ix, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func (ix *Index) has(name, zip string) bool {
	for _, i := range ix.byZIP[zip] {
		if ix.entries[i].name == name {
			return true
		}
	}
	return false
}

func TestLoad(t *testing.T) {
	ix := loadIndex(t)
	if ix.Len() < 10000 {
		t.Errorf("index has only %d entries, expected the streets of Region Hannover (>10000)", ix.Len())
	}
	for _, s := range []struct{ name, zip string }{
		{"Lister Meile", "30161"}, {"Lister Meile", "30159"}, {"Mühlenweg", "30455"},
		{"Goethestr.", "30169"}, {"Hildesheimer Str.", "30159"},
	} {
		if !ix.has(s.name, s.zip) {
			t.Errorf("test street %q (%s) is missing from the index; update the corpus", s.name, s.zip)
		}
	}
}

func TestMatchCorpus(t *testing.T) {
	ix := loadIndex(t)
	tests := []struct {
		name   string
		zip    string
		in     string
		kind   Kind
		top    string // expected first candidate: "Name ZIP"
		number string
		suffix string
	}{
		// Spelling variants of one street: all accepted without asking.
		{"strasse", "30159", "Hildesheimer Strasse 20", Exact, "Hildesheimer Str. 30159", "20", ""},
		{"eszett", "30159", "Hildesheimer Straße 20", Exact, "Hildesheimer Str. 30159", "20", ""},
		{"short", "30159", "hildesheimer str 20", Exact, "Hildesheimer Str. 30159", "20", ""},
		{"hyphen", "30159", "Hildesheimer-Str. 20", Exact, "Hildesheimer Str. 30159", "20", ""},
		{"upper", "30159", "HILDESHEIMER STR. 20A", Exact, "Hildesheimer Str. 30159", "20", "a"},
		{"no space", "30159", "HildesheimerStr 20", Exact, "Hildesheimer Str. 30159", "20", ""},
		{"exact", "30161", "Lister Meile 12", Exact, "Lister Meile 30161", "12", ""},

		// Typos: suggested, the right street first.
		{"double letter", "30161", "Lisster Meile 12", Suggest, "Lister Meile 30161", "12", ""},
		{"missing letter", "30161", "Listr Meile 12", Suggest, "Lister Meile 30161", "12", ""},
		{"swapped letters", "30161", "Lsiter Meile 12", Suggest, "Lister Meile 30161", "12", ""},

		// Umlauts typed without dots, in both variants.
		{"umlaut dropped", "30455", "Muhlenweg 3", Exact, "Mühlenweg 30455", "3", ""},
		{"umlaut as ue", "30455", "Muehlenweg 3", Exact, "Mühlenweg 30455", "3", ""},
		{"umlaut typed", "30455", "Mühlenweg 3", Exact, "Mühlenweg 30455", "3", ""},
		{"umlaut dropped, upper", "30455", "MUHLENWEG 3", Exact, "Mühlenweg 30455", "3", ""},
		{"goethe ok", "30169", "Goethestrasse", Exact, "Goethestr. 30169", "", ""},
		{"goethe without e", "30169", "Gothestr.", Suggest, "Goethestr. 30169", "", ""},

		// The number first (English order), with suffix and range.
		{"number first", "30161", "12 Lister Meile", Exact, "Lister Meile 30161", "12", ""},
		{"number first suffix", "30161", "12a Lister Meile", Exact, "Lister Meile 30161", "12", "a"},
		{"number first spaced suffix", "30161", "12 a Lister Meile", Exact, "Lister Meile 30161", "12", "a"},
		{"range", "30161", "Lister Meile 12-14", Exact, "Lister Meile 30161", "12", ""},
		{"number first with typo", "30161", "12 Lisster Meile", Suggest, "Lister Meile 30161", "12", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := ix.Match(tc.zip, hannover, tc.in)
			if r.Kind != tc.kind {
				t.Fatalf("Match(%q, %q) kind = %v, want %v (candidates %+v)", tc.zip, tc.in, r.Kind, tc.kind, r.Candidates)
			}
			if len(r.Candidates) == 0 {
				t.Fatalf("no candidates for %q", tc.in)
			}
			if got := r.Candidates[0].Name + " " + r.Candidates[0].ZIP; got != tc.top {
				t.Errorf("top = %q, want %q (all: %+v)", got, tc.top, r.Candidates)
			}
			if r.Number != tc.number || r.Suffix != tc.suffix {
				t.Errorf("number/suffix = %q/%q, want %q/%q", r.Number, r.Suffix, tc.number, tc.suffix)
			}
			if r.NeedsNumber != (tc.number == "") {
				t.Errorf("NeedsNumber = %v for number %q", r.NeedsNumber, r.Number)
			}
			if r.Widened {
				t.Error("must not widen: the street is in the typed postal code")
			}
			if len(r.Candidates) > MaxCandidates {
				t.Errorf("%d candidates, max %d", len(r.Candidates), MaxCandidates)
			}
			for _, c := range r.Candidates {
				if c.Score < SuggestThreshold || c.Score > 1 {
					t.Errorf("candidate %+v outside 0.75..1", c)
				}
			}
		})
	}
}

// Lister Meile is filed under 30159 and 30161 only (OpenStreetMap assigns a street to the
// postal code of its centre). Someone living in 30163 or 30165 still has to find it.
func TestMatchWidensToNeighbouringZIP(t *testing.T) {
	ix := loadIndex(t)
	for _, zip := range []string{"30163", "30165"} {
		if ix.has("Lister Meile", zip) {
			t.Skipf("Lister Meile now exists in %s; pick another neighbouring postal code", zip)
		}
		r := ix.Match(zip, hannover, "Lister Meile 20a")
		if !r.Widened {
			t.Errorf("%s: expected the search to widen", zip)
		}
		// Two postal codes have this exact name: not auto-accepted, the user sees both ZIPs.
		if r.Kind != Suggest || len(r.Candidates) < 2 {
			t.Fatalf("%s: kind %v, candidates %+v", zip, r.Kind, r.Candidates)
		}
		zips := map[string]bool{}
		for _, c := range r.Candidates[:2] {
			if c.Name != "Lister Meile" || c.Score != 1 {
				t.Errorf("%s: top candidates should be the exact street, got %+v", zip, c)
			}
			zips[c.ZIP] = true
		}
		if !zips["30159"] || !zips["30161"] {
			t.Errorf("%s: expected both 30159 and 30161, got %v", zip, zips)
		}
		if r.Number != "20" || r.Suffix != "a" {
			t.Errorf("number/suffix = %q/%q", r.Number, r.Suffix)
		}
	}
	// An exact match in a single other postal code is accepted, and the bot sees the new ZIP.
	r := ix.Match("30161", hannover, "Mühlenweg 3")
	if r.Kind != Suggest && r.Kind != Exact {
		t.Fatalf("kind %v", r.Kind)
	}
	if !r.Widened || r.Candidates[0].ZIP == "30161" {
		t.Errorf("expected a street from another postal code, got %+v widened=%v", r.Candidates, r.Widened)
	}
}

func TestMatchUnknownZIPSearchesTheMunicipality(t *testing.T) {
	ix := loadIndex(t)
	r := ix.Match("00000", hannover, "Hildesheimer Str. 1")
	if !r.Widened || len(r.Candidates) == 0 {
		t.Fatalf("widened=%v candidates=%+v", r.Widened, r.Candidates)
	}
	// Without municipality keys there is nothing to search.
	if r := ix.Match("00000", nil, "Hildesheimer Str. 1"); r.Kind != None {
		t.Errorf("kind = %v, want none", r.Kind)
	}
}

func TestMatchNonsenseFindsNothing(t *testing.T) {
	ix := loadIndex(t)
	for _, in := range []string{
		"xyzzy", "qwertzuiop 5", "asdfghjkl", "Pizzeria Roma 5", "blablabla",
		"Lorem ipsum dolor", "12345", "???", "", "   ", "a", "ab", "zzzzzzzz 1",
		"The quick brown fox", "ffffffffffff",
	} {
		r := ix.Match("30161", hannover, in)
		if r.Kind != None || len(r.Candidates) != 0 {
			t.Errorf("Match(%q) = %v %+v, want none", in, r.Kind, r.Candidates)
		}
	}
}

func TestMatchNoNumber(t *testing.T) {
	ix := loadIndex(t)
	r := ix.Match("30161", hannover, "Lister Meile")
	if r.Kind != Exact || !r.NeedsNumber || r.Number != "" {
		t.Errorf("kind %v needsNumber %v number %q", r.Kind, r.NeedsNumber, r.Number)
	}
}

func TestMatchSuggestionsAreSortedAndLimited(t *testing.T) {
	ix := loadIndex(t)
	r := ix.Match("30161", hannover, "Lister")
	if r.Kind != Suggest {
		t.Fatalf("kind %v", r.Kind)
	}
	if len(r.Candidates) > MaxCandidates {
		t.Errorf("%d candidates", len(r.Candidates))
	}
	for i := 1; i < len(r.Candidates); i++ {
		if r.Candidates[i].Score > r.Candidates[i-1].Score {
			t.Errorf("candidates not sorted by score: %+v", r.Candidates)
		}
	}
}

// A tiny hand-made index, for rules that must not depend on the real data.
func smallIndex(t *testing.T, rows ...string) *Index {
	t.Helper()
	ix, err := LoadFrom(strings.NewReader("Name,ZIP,Municipality,RegionalKey\n" + strings.Join(rows, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func TestExactPrefersOfficialSpelling(t *testing.T) {
	// If both spellings exist, "Muhlenweg" means the one that is spelled that way.
	ix := smallIndex(t,
		"Mühlenweg,30001,Teststadt,03241001",
		"Muhlenweg,30001,Teststadt,03241001",
	)
	r := ix.Match("30001", hannover, "Muhlenweg 1")
	if r.Kind != Exact || r.Candidates[0].Name != "Muhlenweg" {
		t.Errorf("%v %+v", r.Kind, r.Candidates)
	}
	// Two streets whose names only differ by spelling variants (OSM duplicates): ask.
	ix = smallIndex(t,
		"Musterstr.,30001,Teststadt,03241001",
		"Musterstraße,30001,Teststadt,03241001",
	)
	r = ix.Match("30001", hannover, "Musterstrasse 1")
	if r.Kind != Suggest || len(r.Candidates) != 2 {
		t.Errorf("%v %+v", r.Kind, r.Candidates)
	}
}

func TestMatchNames(t *testing.T) {
	names := []string{"Musterstr.", "Musterweg", "Neubaugebiet Süd", "Am Markt"}
	tests := []struct {
		in   string
		kind Kind
		top  string
	}{
		{"Musterstraße 4", Exact, "Musterstr."},
		{"Muster-Str. 4", Exact, "Musterstr."},
		{"Nuebaugebiet Sud", Suggest, "Neubaugebiet Süd"},
		{"Neubaugebiet Sued", Exact, "Neubaugebiet Süd"},
		{"Am Markt", Exact, "Am Markt"},
		{"Mustrstr 4", Suggest, "Musterstr."},
		{"qqqqqqqq", None, ""},
	}
	for _, tc := range tests {
		r := MatchNames(names, tc.in)
		if r.Kind != tc.kind {
			t.Errorf("MatchNames(%q) kind = %v, want %v (%+v)", tc.in, r.Kind, tc.kind, r.Candidates)
			continue
		}
		if tc.top != "" && r.Candidates[0].Name != tc.top {
			t.Errorf("MatchNames(%q) top = %q, want %q", tc.in, r.Candidates[0].Name, tc.top)
		}
		if tc.top != "" && r.Candidates[0].ZIP != "" {
			t.Errorf("a plain name list has no ZIP, got %q", r.Candidates[0].ZIP)
		}
	}
}

// TestTuning guards the numbers reported for the thresholds: if someone changes a weight,
// this shows what it does to real typos and to nonsense.
func TestTuning(t *testing.T) {
	if testing.Short() {
		t.Skip("takes a few seconds")
	}
	ix := loadIndex(t)
	rng := rand.New(rand.NewSource(1))

	total, top1, missing := 0, 0, 0
	for n := 0; n < len(ix.entries); n += 6 {
		e := ix.entries[n]
		r := []rune(e.name)
		if len(r) < 5 {
			continue
		}
		i := 1 + rng.Intn(len(r)-2)
		swapped := append([]rune{}, r...)
		swapped[i], swapped[i+1] = swapped[i+1], swapped[i]
		for _, typo := range []string{
			string(r[:i]) + string(r[i+1:]),                  // letter missing
			string(r[:i+1]) + string(r[i]) + string(r[i+1:]), // letter doubled
			string(swapped), // two letters swapped
		} {
			if strings.ContainsAny(typo, "0123456789") {
				continue // house-number parsing would change the street text
			}
			total++
			res := ix.Match(e.zip, []string{e.regionalKey}, typo)
			if len(res.Candidates) == 0 {
				missing++
			} else if res.Candidates[0].Name == e.name && res.Candidates[0].ZIP == e.zip {
				top1++
			}
		}
	}
	if rate := float64(top1) / float64(total); rate < 0.985 {
		t.Errorf("only %.1f%% of %d typos have the right street first", 100*rate, total)
	}
	if rate := float64(missing) / float64(total); rate > 0.01 {
		t.Errorf("%.1f%% of typos found nothing at all", 100*rate)
	}

	const letters = "abcdefghijklmnopqrstuvwxyz"
	hits, runs := 0, 1500
	for n := 0; n < runs; n++ {
		b := make([]byte, 5+rng.Intn(10))
		for i := range b {
			b[i] = letters[rng.Intn(len(letters))]
		}
		if len(b) > 6 && rng.Intn(3) == 0 {
			b[len(b)/2] = ' '
		}
		if ix.Match("30161", hannover, string(b)).Kind != None {
			hits++
		}
	}
	if rate := float64(hits) / float64(runs); rate > 0.005 {
		t.Errorf("%.2f%% of random strings produced a suggestion, want <= 0.5%%", 100*rate)
	}
}

// The plan asks for less than 1 ms for a match inside the largest postal code.
func BenchmarkMatchLargestZIP(b *testing.B) {
	ix := loadIndex(b)
	zip, size := "", 0
	for z, idx := range ix.byZIP {
		if len(idx) > size || (len(idx) == size && z < zip) {
			zip, size = z, len(idx)
		}
	}
	b.Logf("largest postal code %s has %d streets", zip, size)
	keys := []string{ix.entries[ix.byZIP[zip][0]].regionalKey}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// A typo that is found in the postal code, so the search does not widen.
		ix.Match(zip, keys, "Hauptstrasse 12")
	}
}

// BenchmarkMatchWidening is the slow case: the whole of Hannover is scored.
func BenchmarkMatchWidening(b *testing.B) {
	ix := loadIndex(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.Match("30163", hannover, "Lister Meile 20a")
	}
}

func TestBenchmarkBudget(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	res := testing.Benchmark(BenchmarkMatchLargestZIP)
	// A generous 1 ms ceiling for a slow CI machine; the real value is far below.
	if ns := res.NsPerOp(); ns > 1_000_000 {
		t.Errorf("one match in the largest postal code took %d ns, plan limit is 1 ms", ns)
	}
}
