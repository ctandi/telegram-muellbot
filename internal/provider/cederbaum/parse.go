package cederbaum

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PuerkitoBio/goquery"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Everything that reads Cederbaum's HTML is in this file, works on bytes only and has
// fixture tests. A layout change must end as ErrUnexpectedPage (loud), never as an
// empty result (silent): an empty answer would look like "no pickups".

// entry is one <option> of the street select together with its dates, with the
// website's index already resolved. The index must never leave this function: it
// shifts whenever Cederbaum edits the list (PLAN.md §3.7).
type entry struct {
	Label string   // option text, trimmed, otherwise exactly as on the page
	Dates []string // "YYYY-MM-DD", sorted; empty when the website has no dates for it
}

// rateRe finds the inline JavaScript array with the dates. The page writes
// `var rate = ["dd.mm.yyyy,dd.mm.yyyy", ...];`. The strings contain only digits, dots
// and commas, so the array is valid JSON and `[^\]]*` cannot run past its end.
var rateRe = regexp.MustCompile(`var\s+rate\s*=\s*(\[[^\]]*\])`)

// parsePage extracts all entries from the page. It fails with ErrUnexpectedPage when the
// street select or the dates array is missing, when an option points to a position that
// does not exist in the array (the mapping would be wrong, so no dates are better than
// wrong dates), or when not a single entry has dates.
func parsePage(body []byte) ([]entry, error) {
	// The page is UTF-8 today. If that ever changes, street names with umlauts would
	// silently turn into garbage and never match, so fail loudly instead.
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("cederbaum: page is not valid UTF-8: %w", ErrUnexpectedPage)
	}
	m := rateRe.FindSubmatch(body)
	if m == nil {
		return nil, fmt.Errorf("cederbaum: dates array not found: %w", ErrUnexpectedPage)
	}
	var rate []string
	if err := json.Unmarshal(m[1], &rate); err != nil {
		return nil, fmt.Errorf("cederbaum: dates array unreadable: %w", ErrUnexpectedPage)
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("cederbaum: page unreadable: %w", ErrUnexpectedPage)
	}
	sel := doc.Find(`select[name="streets"]`)
	if sel.Length() == 0 {
		return nil, fmt.Errorf("cederbaum: street list not found: %w", ErrUnexpectedPage)
	}

	var out []entry
	seen := map[string]bool{}
	withDates := 0
	broken := false
	sel.First().Find("option").Each(func(_ int, o *goquery.Selection) {
		v, _ := o.Attr("value")
		idx, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || idx < 0 {
			return // the placeholder "Wählen Sie Ihre Straße aus" has value -1
		}
		label := strings.TrimSpace(o.Text())
		if label == "" {
			return
		}
		if idx >= len(rate) {
			broken = true
			return
		}
		// Six streets appear twice, once with a trailing space (same dates, checked
		// 2026-12-14). After trimming they have the same label, so they must also have
		// one Key: keep the first.
		if seen[label] {
			return
		}
		seen[label] = true
		dates := parseDates(rate[idx])
		if len(dates) > 0 {
			withDates++
		}
		out = append(out, entry{Label: label, Dates: dates})
	})
	if broken {
		return nil, fmt.Errorf("cederbaum: street list and dates array do not match: %w", ErrUnexpectedPage)
	}
	if withDates == 0 {
		return nil, fmt.Errorf("cederbaum: no street has any dates: %w", ErrUnexpectedPage)
	}
	return out, nil
}

// parseDates turns "08.10.2026,22.10.2026" into sorted ISO dates. One unreadable
// date makes the whole entry count as "no dates" instead of dropping just that day:
// a calendar with a hole in it is worse than an honest error.
func parseDates(s string) []string {
	var out []string
	for _, d := range strings.Split(s, ",") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		t, err := time.Parse("02.01.2006", d)
		if err != nil {
			return nil
		}
		out = append(out, t.Format("2006-01-02"))
	}
	// The page lists them in order already; sorting makes that independent of it.
	sort.Strings(out)
	return dedupSorted(out)
}

func dedupSorted(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// numRange is an inclusive range of house numbers from a label like "1-28".
type numRange struct{ Lo, Hi int }

// section is one option, with the street name and the house numbers it covers
// split off the label.
type section struct {
	Label    string
	Name     string     // label without the numbers: "Adolfstr."
	Ranges   []numRange // empty for a label without numbers (the whole street)
	RangesOK bool       // false when the numbers in the label could not be understood
	Dates    []string
}

// part is one piece of the number list: "1-28", "50" or "1-5 a" (the letter after a
// number is a house-number suffix; we compare only the digits, see contains).
var partRe = regexp.MustCompile(`^(\d+)\s*[A-Za-z]?\s*(?:-\s*(\d+)\s*[A-Za-z]?)?$`)

// splitLabel separates "Adolfstr. 1-28 / 43-66" into the name and the number ranges.
// The label patterns seen on the live page (checked 2026-12-14) are listed in
// testdata/README.md. A label without any digit is a whole street. When the tail
// cannot be understood, the name is still the text before the first digit (so the
// section stays attached to its street) and ok is false, so Resolve never guesses
// which section is meant.
func splitLabel(label string) (name string, ranges []numRange, ok bool) {
	d := strings.IndexAny(label, "0123456789")
	if d < 0 {
		return label, nil, true
	}
	name = strings.TrimSpace(label[:d])
	if name == "" {
		return label, nil, false
	}
	for _, p := range strings.Split(label[d:], "/") {
		m := partRe.FindStringSubmatch(strings.TrimSpace(p))
		if m == nil {
			return name, nil, false
		}
		lo, _ := strconv.Atoi(m[1])
		hi := lo
		if m[2] != "" {
			hi, _ = strconv.Atoi(m[2])
		}
		if hi < lo {
			return name, nil, false
		}
		ranges = append(ranges, numRange{lo, hi})
	}
	return name, ranges, true
}

// contains says whether the section's ranges include the house number. The suffix
// (12a) is ignored on purpose: the labels say "1-29 A" for "up to and including 29a",
// so house 29b is still inside, and no label separates 12 from 12a.
func (s section) contains(n int) bool {
	for _, r := range s.Ranges {
		if n >= r.Lo && n <= r.Hi {
			return true
		}
	}
	return false
}

// page is the parsed website: all sections, in page order.
type page struct {
	Sections []section
	byLabel  map[string]int
}

func buildPage(entries []entry) *page {
	p := &page{Sections: make([]section, 0, len(entries)), byLabel: make(map[string]int, len(entries))}
	for _, e := range entries {
		name, ranges, ok := splitLabel(e.Label)
		p.byLabel[e.Label] = len(p.Sections)
		p.Sections = append(p.Sections, section{Label: e.Label, Name: name, Ranges: ranges, RangesOK: ok, Dates: e.Dates})
	}
	return p
}

func (p *page) find(label string) (section, bool) {
	i, ok := p.byLabel[strings.TrimSpace(label)]
	if !ok {
		return section{}, false
	}
	return p.Sections[i], true
}

// sectionsOfStreet returns all sections whose street name matches. Both sides go
// through streets.Key, so "Adolfstraße" (OpenStreetMap) finds "Adolfstr." (Cederbaum).
func (p *page) sectionsOfStreet(street string) []section {
	want := streets.Key(street)
	if want == "" {
		return nil
	}
	var out []section
	for _, s := range p.Sections {
		if streets.Key(s.Name) == want {
			out = append(out, s)
		}
	}
	return out
}

// streetNames returns every street name once (different sections and spellings that
// normalize equally count as one), in page order.
func (p *page) streetNames() []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range p.Sections {
		k := streets.Key(s.Name)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s.Name)
	}
	return out
}

// pickups converts a section's dates. Everything is the blue paper bin.
func pickups(dates []string) []provider.Pickup {
	shifted := shiftedDays(dates)
	out := make([]provider.Pickup, 0, len(dates))
	for _, d := range dates {
		out = append(out, provider.Pickup{Day: d, Type: waste.Paper, RawLabel: rawLabel, Shifted: shifted[d]})
	}
	return out
}

// shiftedDays finds days that were moved because of a public holiday.
//
// The website has no flag for it. Its `rate` array already contains the moved dates
// (checked 2026-12-14: Christmas 2026 and New Year 2027 are in it), so the only trace
// is that a moved day falls on another weekday than the rest of that street's dates.
// A date counts as moved when most of the street's dates (at least two thirds, and at
// least three dates) share one weekday and this one does not. For streets with an
// irregular pattern nothing is flagged: a wrong "moved" hint is worse than none.
func shiftedDays(dates []string) map[string]bool {
	if len(dates) < 3 {
		return nil
	}
	count := map[time.Weekday]int{}
	days := make([]time.Weekday, len(dates))
	for i, d := range dates {
		t, err := time.Parse("2006-01-02", d)
		if err != nil {
			return nil
		}
		days[i] = t.Weekday()
		count[days[i]]++
	}
	var mode time.Weekday
	best := 0
	for wd, n := range count {
		if n > best {
			mode, best = wd, n
		}
	}
	if best*3 < len(dates)*2 {
		return nil
	}
	out := map[string]bool{}
	for i, d := range dates {
		if days[i] != mode {
			out[d] = true
		}
	}
	return out
}
