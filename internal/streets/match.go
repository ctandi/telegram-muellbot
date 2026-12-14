package streets

import (
	"cmp"
	"slices"
)

// Thresholds (fixed with the test corpus in match_test.go; PLAN.md §3.9 gives the starting values).
const (
	// SuggestThreshold is the lowest score that is shown as a "Did you mean" button.
	SuggestThreshold = 0.75
	// WidenThreshold: if the best score inside the entered postal code is below this,
	// the search widens to all streets of the municipality. PLAN.md starts at 0.85, but
	// measured on the real index a wrong-but-similar street in the typed postal code
	// ("Lister Platz" for "Lister Meile") scores up to 0.90 and would block the
	// widening; real typos of an existing street score 0.90-0.99 (median 0.99).
	WidenThreshold = 0.92
	// MaxCandidates is how many suggestions are returned (a Telegram keyboard stays readable).
	MaxCandidates = 5
)

// Kind says what the bot should do with a Result.
type Kind int

const (
	None    Kind = iota // nothing close enough: "street not found in this postal code"
	Exact               // exactly one street matches after normalization: accept without asking
	Suggest             // show Candidates as "Meintest du ...?" buttons
)

func (k Kind) String() string {
	switch k {
	case Exact:
		return "exact"
	case Suggest:
		return "suggest"
	}
	return "none"
}

// Candidate is one street from the index (or from a provider's list, then ZIP is empty).
type Candidate struct {
	Name         string // spelled the way the index spells it, e.g. "Lister Meile"
	ZIP          string // may differ from the typed one after widening: the bot shows it
	Municipality string
	RegionalKey  string
	Score        float64 // 0..1; 1 only for a normalized-key match
}

// Result is the outcome of one match. Street, Number and Suffix are what ParseInput made
// of the text. They are the user's own words: never log them.
type Result struct {
	Kind        Kind
	Candidates  []Candidate // 1 for Exact, up to MaxCandidates for Suggest, none for None
	Street      string
	Number      string
	Suffix      string
	NeedsNumber bool // no house number was typed: ask for it once the street is confirmed
	Widened     bool // the entered postal code was not enough and the municipality was searched
}

// Match checks the typed text against the street index.
//
// Streets of the entered postal code are searched first. Only if the best score there is
// below WidenThreshold does the search extend to all streets of regionalKeys (the
// municipalities of the area), because OpenStreetMap files a long street under just one
// of its postal codes (PLAN.md §3.9). The text never leaves this function.
func (ix *Index) Match(zip string, regionalKeys []string, input string) Result {
	res, q := parse(input)
	if q == nil {
		return res
	}

	// Pool 1: the entered postal code.
	zipIdx := ix.byZIP[zip]
	cands := ix.score(q, zipIdx, zip)
	if !bestAtLeast(cands, WidenThreshold) && len(regionalKeys) > 0 {
		inZIP := make(map[int32]bool, len(zipIdx))
		for _, i := range zipIdx {
			inZIP[i] = true
		}
		var extra []int32
		for _, k := range regionalKeys {
			for _, i := range ix.byKey[k] {
				if !inZIP[i] {
					extra = append(extra, i)
				}
			}
		}
		if len(extra) > 0 {
			cands = append(cands, ix.score(q, extra, zip)...)
			res.Widened = true
		}
	}
	return decide(res, cands)
}

// MatchNames does the same fuzzy matching over a plain list of street names. The bot uses
// it as the fallback when the user says "Nicht dabei": the list is then the provider's own
// street list (e.g. aha's streets of a municipality), which can contain streets that
// OpenStreetMap does not have. Candidates have no ZIP.
//
// The names are prepared on every call, which is fine for the few thousand names of one
// municipality but not meant for hot loops.
func MatchNames(names []string, input string) Result {
	res, q := parse(input)
	if q == nil {
		return res
	}
	var cands []scored
	for _, n := range names {
		p := prepare(n)
		if sc, kind := rate(q, &p); sc >= SuggestThreshold || kind != notExact {
			cands = append(cands, scored{c: Candidate{Name: n, Score: sc}, exact: kind})
		}
	}
	return decide(res, cands)
}

// scored is a candidate with how exactly its key matched.
type scored struct {
	c     Candidate
	exact exactKind
	local bool // in the entered postal code (sorts first on equal scores)
}

type exactKind int

const (
	notExact   exactKind = iota
	exactAE              // same key in the official ae/oe/ue spelling
	exactLoose           // same key only with umlauts reduced to bare vowels ("Muhlenweg")
)

func bestAtLeast(c []scored, t float64) bool {
	for _, s := range c {
		if s.c.Score >= t {
			return true
		}
	}
	return false
}

// parse splits the input and prepares the street text. q is nil when there is no street
// text to match (the Result then already says None).
func parse(input string) (Result, *prepared) {
	street, number, suffix := ParseInput(input)
	res := Result{Street: street, Number: number, Suffix: suffix, NeedsNumber: number == ""}
	if Key(street) == "" {
		return res, nil
	}
	q := prepare(street)
	return res, &q
}

func rate(q, s *prepared) (float64, exactKind) {
	sc, ae, loose := score(q, s)
	switch {
	case ae:
		return sc, exactAE
	case loose:
		return sc, exactLoose
	}
	return sc, notExact
}

// score rates the streets at the given positions. Streets below SuggestThreshold are
// dropped right away unless they are exact, so the result list stays small.
func (ix *Index) score(q *prepared, idx []int32, zip string) []scored {
	var out []scored
	for _, i := range idx {
		e := &ix.entries[i]
		sc, kind := rate(q, &e.prep)
		if sc < SuggestThreshold && kind == notExact {
			continue
		}
		out = append(out, scored{
			c:     Candidate{Name: e.name, ZIP: e.zip, Municipality: e.municipality, RegionalKey: e.regionalKey, Score: sc},
			exact: kind,
			local: e.zip == zip,
		})
	}
	return out
}

// decide turns scored candidates into the final Result.
func decide(res Result, cands []scored) Result {
	// "Exactly one exact match" is accepted without asking. The official spelling wins
	// over the bare-vowel spelling, so "Muhlenweg" is only auto-accepted when no street
	// is spelled exactly like that. Several exact matches (the same name in several
	// postal codes) are shown as suggestions with their ZIPs.
	for _, kind := range []exactKind{exactAE, exactLoose} {
		var hit []scored
		for _, s := range cands {
			if s.exact == kind {
				hit = append(hit, s)
			}
		}
		if len(hit) == 1 {
			res.Kind = Exact
			res.Candidates = []Candidate{hit[0].c}
			return res
		}
		if len(hit) > 0 {
			break
		}
	}

	slices.SortFunc(cands, func(a, b scored) int {
		if c := cmp.Compare(b.c.Score, a.c.Score); c != 0 {
			return c
		}
		if a.local != b.local {
			if a.local {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(a.c.Name, b.c.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.c.ZIP, b.c.ZIP)
	})
	for _, s := range cands {
		if len(res.Candidates) == MaxCandidates {
			break
		}
		if s.c.Score >= SuggestThreshold {
			res.Candidates = append(res.Candidates, s.c)
		}
	}
	if len(res.Candidates) > 0 {
		res.Kind = Suggest
	}
	return res
}
