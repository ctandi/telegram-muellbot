// Package cederbaum is the adapter for the private firm Cederbaum and its blue paper
// bin ("Blaue Tonne") in Braunschweig, https://www.cederbaum.de/blaue-tonne/
// (PLAN.md §3.7). Provider ID: "cederbaum_bs".
//
// # What the website really does (checked live on 2026-12-14)
//
// The page is a ~415 KB WordPress/Elementor page (UTF-8, HTTP 200, no cookie, no
// session, no bot protection; robots.txt answers 200). One GET contains EVERYTHING:
//
//   - <select name="streets"> with 1,820 options (plus a placeholder option with value
//     -1). The option value is a plain number 0..1819, in page order, and the label is
//     the street, sometimes followed by the house numbers of that section
//     ("Adolfstr. 31-42", "Adolfstr. 1-28 / 43-66"). The label patterns are listed in
//     testdata/README.md.
//   - an inline script `var rate = ["dd.mm.yyyy,dd.mm.yyyy,...", ...]` with exactly one
//     string per option; the option value is the position in that array. The page's
//     own JavaScript shows last month, this month and the next two.
//
// Facts found by analysing the full page:
//
//   - Labels are NOT unique as written: six streets appear twice, the second time with
//     a trailing space (same dates). After trimming the label is unique, so the Key is
//     built from the trimmed label and the duplicates collapse into one.
//   - No option is without dates (every one of the 1,820 entries has 4-18 dates). The
//     code still copes with an empty entry: Fetch reports ErrNoPickups for it, FetchAll
//     leaves it out quietly.
//   - HOLIDAY SHIFTS ARE ALREADY IN `rate`. Christmas week 2026 shows it: 156 entries
//     have 24.12.2026 (a Thursday) where their weekly rhythm says Friday 25.12.,
//     103 have Saturday 02.01.2027 for Friday 01.01., and the days after the shift
//     continue the old rhythm (a four-week street goes 27.11., 24.12., 22.01.).
//     So no second page ("Terminverschiebungen") has to be read. There is no marker
//     for a moved day; Pickup.Shifted is derived from the weekday (see shiftedDays) and
//     is a best effort. Not verified: how early Cederbaum puts a LATER holiday into the
//     array (we only saw those up to 2027-01-29).
//   - DATA HORIZON: the array covers 2026-10-01 to 2027-01-29 (88 different days,
//     4 months; every entry ends in the last 4 weeks of January). It also contains
//     the past (October, November). The bot's own data_until logic handles that. Not
//     verified: whether Cederbaum extends the block every month or publishes a new
//     block in one go; the refresher simply reads it daily.
//   - The index shifts when Cederbaum edits the list (hence the Key rule below).
//
// # What identifies a schedule (the Key)
//
//	cederbaum_bs:<option label, trimmed, exactly as on the page>
//	e.g. cederbaum_bs:Adolfstr. 31-42
//
// Params: {"label": "<same label>"}. The array index is NEVER stored. Fetch finds the
// label again on every call, so a re-ordered list still yields the right dates (and a
// removed label yields provider.ErrNotFound).
//
// # Bulk provider
//
// FetchAll downloads the page ONCE and returns every entry that has dates, keyed by
// Address.Key (PLAN.md §3.5). It always downloads fresh and refreshes the cache. Fetch
// (one address, used while somebody sets up) and Resolve/SearchStreets may be served
// from the cache for 24 hours, so a wizard does not download 415 KB per click.
//
// # Politeness
//
// Every request carries the User-Agent "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"
// and at most one request per second leaves the adapter (Options.MinInterval). The
// adapter never logs addresses, street names or typed text.
package cederbaum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// ProviderID is the value of Address.Provider and the prefix of every Key.
const ProviderID = "cederbaum_bs"

// DefaultURL is the page with the street list and all dates.
const DefaultURL = "https://www.cederbaum.de/blaue-tonne/"

// UserAgent identifies us to the website, with a way to reach the project.
const UserAgent = "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"

// City is the only place Cederbaum serves for the blue bin in this bot.
const City = "Braunschweig"

// rawLabel is the label stored with every pickup. Cederbaum's page has no per-date
// label, the whole page is about the blue bin.
const rawLabel = "Blaue Tonne"

// cacheScope is the street_cache key for the parsed page (street list + dates).
const cacheScope = "page"

// cacheTTL: how long Resolve, SearchStreets and Fetch may reuse a downloaded page.
// The refresher's FetchAll refreshes the cache once a day anyway.
const cacheTTL = 24 * time.Hour

// maxBody stops a misbehaving server from filling our memory. The real page is ~415 KB.
const maxBody = 8 << 20

// minQueryLen: shorter searches would match half of the list.
const minQueryLen = 3

// maxSearchResults keeps the keyboard readable.
const maxSearchResults = 25

var (
	// ErrUnexpectedPage means Cederbaum answered, but the page no longer looks the way
	// this adapter expects. The website changed: someone has to look at it.
	ErrUnexpectedPage = errors.New("cederbaum: unexpected page layout")
	// ErrNoPickups means the website has no dates for this address. That is an error
	// and never "this address has no pickups", because a layout change looks the same.
	ErrNoPickups = errors.New("cederbaum: no pickup dates found")
)

// Options configures an Adapter. Every field is optional.
type Options struct {
	BaseURL     string               // default DefaultURL; tests point it at a local server
	HTTPClient  *http.Client         // default: 30 s timeout
	Cache       provider.StreetCache // nil: no caching, every call downloads the page
	Now         func() time.Time     // default time.Now; used for cache expiry
	MinInterval time.Duration        // minimum gap between requests; 0 = 1 s, negative = none (tests)
}

// Adapter implements provider.Provider and provider.BulkFetcher for Cederbaum.
// It is safe for concurrent use.
type Adapter struct {
	baseURL string
	client  *http.Client
	cache   provider.StreetCache
	now     func() time.Time
	minGap  time.Duration

	mu   sync.Mutex // serialises requests and holds last
	last time.Time

	// loadMu makes concurrent callers share one download: the second caller waits
	// and then finds the page in the cache.
	loadMu sync.Mutex
}

var (
	_ provider.Provider    = (*Adapter)(nil)
	_ provider.BulkFetcher = (*Adapter)(nil)
)

// New creates the adapter.
func New(o Options) *Adapter {
	a := &Adapter{baseURL: o.BaseURL, client: o.HTTPClient, cache: o.Cache, now: o.Now, minGap: o.MinInterval}
	if a.baseURL == "" {
		a.baseURL = DefaultURL
	}
	if a.client == nil {
		a.client = &http.Client{Timeout: 30 * time.Second}
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.minGap == 0 {
		a.minGap = time.Second
	}
	return a
}

// ID implements provider.Provider.
func (a *Adapter) ID() string { return ProviderID }

// DisplayName implements provider.Provider.
func (a *Adapter) DisplayName(lang string) string {
	if lang == "en" {
		return "Cederbaum (blue paper bin)"
	}
	return "Cederbaum (Blaue Tonne)"
}

// address builds the final Address of a section. The Key contains the label and not
// the array index, because the index shifts when Cederbaum edits the list.
func address(label string) provider.Address {
	return provider.Address{
		Provider: ProviderID,
		Key:      ProviderID + ":" + label,
		Params:   map[string]string{"label": label},
		Label:    label + ", " + City,
		City:     City,
	}
}

// Resolve matches the confirmed street (spelled like the street index, e.g.
// "Adolfstraße") and house number to Cederbaum's sections.
//
//   - Street not on Cederbaum's list: 0 candidates (the bot then offers SearchStreets).
//   - One section: that one, whatever the house number.
//   - Several sections: the one whose ranges contain the house number. If two
//     sections contain it but have identical dates (Cederbaum lists some ranges twice,
//     e.g. "Cyriaksring 35-61" and "36-61"), the first is taken. If the number is in
//     no range, in several ranges with different dates, missing, or a label cannot be
//     read: all sections of the street come back as candidates, labelled with
//     Cederbaum's own label, and the user picks.
//
// A section without numbers next to numbered ones (e.g. "Husarenstr." beside
// "Husarenstr. 1-16 / 75-80") is NOT treated as "the rest of the street": on the live
// page it is sometimes the union of the others. It is only offered as a candidate.
func (a *Adapter) Resolve(ctx context.Context, _ coverage.Area, addr provider.NormalizedAddress) ([]provider.Address, error) {
	if strings.TrimSpace(addr.Street) == "" {
		return nil, nil
	}
	p, _, err := a.load(ctx, false)
	if err != nil {
		return nil, err
	}
	secs := p.sectionsOfStreet(addr.Street)
	switch len(secs) {
	case 0:
		return nil, nil
	case 1:
		return []provider.Address{address(secs[0].Label)}, nil
	}

	all := func() []provider.Address {
		out := make([]provider.Address, 0, len(secs))
		for _, s := range secs {
			out = append(out, address(s.Label))
		}
		return out
	}
	n, ok := leadingNumber(addr.HouseNumber)
	if !ok {
		return all(), nil
	}
	var matches []section
	for _, s := range secs {
		if !s.RangesOK {
			// One unreadable label means we cannot tell which section is meant.
			return all(), nil
		}
		if s.contains(n) {
			matches = append(matches, s)
		}
	}
	// Collapse sections that give the same dates: the user cannot care which one.
	var distinct []section
	for _, m := range matches {
		same := false
		for _, d := range distinct {
			if equalDates(d.Dates, m.Dates) {
				same = true
				break
			}
		}
		if !same {
			distinct = append(distinct, m)
		}
	}
	if len(distinct) == 1 {
		return []provider.Address{address(distinct[0].Label)}, nil
	}
	return all(), nil
}

// leadingNumber reads the digits at the start of a house number ("12" or "12a").
func leadingNumber(s string) (int, bool) {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(s[:end])
	return n, err == nil
}

func equalDates(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// NextStep has nothing to ask: Resolve already picked the section, or the user
// picked one of its candidates. It returns StepDone with the final Address (Key,
// Params and Label complete), built again from the label so the result is the same
// whatever the caller passed in.
func (a *Adapter) NextStep(_ context.Context, _ coverage.Area, addr provider.Address, _ []provider.Answer) (provider.Step, provider.Address, error) {
	label := labelOf(addr)
	if label == "" {
		return provider.Step{}, addr, errors.New("cederbaum: address has no label")
	}
	return provider.Step{Kind: provider.StepDone}, address(label), nil
}

// labelOf takes the label from the Params, or from the Key if the Params got lost.
func labelOf(addr provider.Address) string {
	if l := strings.TrimSpace(addr.Params["label"]); l != "" {
		return l
	}
	return strings.TrimSpace(strings.TrimPrefix(addr.Key, ProviderID+":"))
}

// SearchStreets is the "Nicht dabei" fallback: it searches Cederbaum's own street
// list (names without the house numbers, each street once). It needs at least three
// characters. Streets whose normalized name starts with the query come first, then
// those that contain it; if there are none, the spelling-tolerant matcher of
// internal/streets suggests similar names. The query is only compared locally.
func (a *Adapter) SearchStreets(ctx context.Context, _ coverage.Area, query string) ([]string, error) {
	query = strings.TrimSpace(query)
	if len([]rune(query)) < minQueryLen {
		return nil, nil
	}
	p, _, err := a.load(ctx, false)
	if err != nil {
		return nil, err
	}
	names := p.streetNames()
	q, ql := streets.Key(query), streets.LooseKey(query)
	var prefix, contains []string
	for _, n := range names {
		k, kl := streets.Key(n), streets.LooseKey(n)
		switch {
		case strings.HasPrefix(k, q) || strings.HasPrefix(kl, ql):
			prefix = append(prefix, n)
		case strings.Contains(k, q) || strings.Contains(kl, ql):
			contains = append(contains, n)
		}
	}
	sort.Strings(prefix)
	sort.Strings(contains)
	out := append(prefix, contains...)
	if len(out) == 0 {
		for _, c := range streets.MatchNames(names, query).Candidates {
			out = append(out, c.Name)
		}
	}
	if len(out) > maxSearchResults {
		out = out[:maxSearchResults]
	}
	return out, nil
}

// Fetch returns the dates of one address. The page is served from the cache when it
// is younger than 24 hours. If the label is not on that cached page, Cederbaum may
// have renamed it since, so the page is downloaded once more before giving up.
func (a *Adapter) Fetch(ctx context.Context, addr provider.Address) ([]provider.Pickup, error) {
	label := labelOf(addr)
	if label == "" {
		return nil, errors.New("cederbaum: address has no label")
	}
	p, fromCache, err := a.load(ctx, false)
	if err != nil {
		return nil, err
	}
	sec, ok := p.find(label)
	if !ok && fromCache {
		if p, _, err = a.load(ctx, true); err != nil {
			return nil, err
		}
		sec, ok = p.find(label)
	}
	if !ok {
		return nil, provider.ErrNotFound
	}
	if len(sec.Dates) == 0 {
		return nil, ErrNoPickups
	}
	return pickups(sec.Dates), nil
}

// FetchAll implements provider.BulkFetcher: ONE fresh download, every entry that has
// dates, keyed by Address.Key. Entries without dates are left out quietly (the
// refresher then simply keeps what it has for them). The result is never empty: a page
// without any dates is ErrUnexpectedPage already.
func (a *Adapter) FetchAll(ctx context.Context) (map[string][]provider.Pickup, error) {
	p, _, err := a.load(ctx, true)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]provider.Pickup, len(p.Sections))
	for _, s := range p.Sections {
		if len(s.Dates) == 0 {
			continue
		}
		out[address(s.Label).Key] = pickups(s.Dates)
	}
	if len(out) == 0 {
		return nil, ErrNoPickups
	}
	return out, nil
}

// cachedPage is the form in which the parsed page is kept in street_cache: label and
// compact comma-separated ISO dates per entry (about 100 KB of JSON).
type cachedPage [][2]string

// load returns the parsed page. With fresh=false a cached copy younger than 24 hours
// is used; if the website fails, an older copy is still better than an error (street
// lists and a few weeks of dates stay valid). With fresh=true the page is always
// downloaded and there is no fallback, so FetchAll never feeds old data into the
// database as if it were new. A successful download always refreshes the cache.
// fromCache tells the caller whether the page came from the cache.
func (a *Adapter) load(ctx context.Context, fresh bool) (p *page, fromCache bool, err error) {
	a.loadMu.Lock()
	defer a.loadMu.Unlock()

	var stale *page
	if !fresh && a.cache != nil {
		data, at, ok, cerr := a.cache.GetStreetCache(ctx, ProviderID, cacheScope)
		if cerr == nil && ok {
			if cp, perr := decodeCache(data); perr == nil {
				if a.now().Sub(time.Unix(at, 0)) < cacheTTL {
					return cp, true, nil
				}
				stale = cp
			}
		}
	}
	body, err := a.get(ctx)
	var entries []entry
	if err == nil {
		entries, err = parsePage(body)
	}
	if err != nil {
		if stale != nil {
			return stale, true, nil
		}
		return nil, false, err
	}
	if a.cache != nil {
		if data, merr := encodeCache(entries); merr == nil {
			// A failing cache write must not fail the user's request.
			_ = a.cache.PutStreetCache(ctx, ProviderID, cacheScope, data, a.now().Unix())
		}
	}
	return buildPage(entries), false, nil
}

func encodeCache(entries []entry) (string, error) {
	cp := make(cachedPage, 0, len(entries))
	for _, e := range entries {
		cp = append(cp, [2]string{e.Label, strings.Join(e.Dates, ",")})
	}
	b, err := json.Marshal(cp)
	return string(b), err
}

func decodeCache(data string) (*page, error) {
	var cp cachedPage
	if err := json.Unmarshal([]byte(data), &cp); err != nil {
		return nil, err
	}
	if len(cp) == 0 {
		return nil, errors.New("empty cache")
	}
	entries := make([]entry, 0, len(cp))
	for _, c := range cp {
		var dates []string
		if c[1] != "" {
			dates = strings.Split(c[1], ",")
		}
		entries = append(entries, entry{Label: c[0], Dates: dates})
	}
	return buildPage(entries), nil
}

// pace waits until at least minGap has passed since the previous request. The
// mutex is held while waiting, so requests also never overlap.
func (a *Adapter) pace(ctx context.Context) (release func(), err error) {
	a.mu.Lock()
	if a.minGap > 0 && !a.last.IsZero() {
		if wait := a.minGap - time.Since(a.last); wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				a.mu.Unlock()
				return nil, ctx.Err()
			}
		}
	}
	return func() { a.last = time.Now(); a.mu.Unlock() }, nil
}

// get downloads the page. The request carries no user input at all, so error texts
// (which contain the URL) cannot leak any.
func (a *Adapter) get(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL, nil)
	if err != nil {
		return nil, err
	}
	release, err := a.pace(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept-Language", "de")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cederbaum: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("cederbaum: unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("cederbaum: reading the answer failed: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("cederbaum: answer too large: %w", ErrUnexpectedPage)
	}
	return body, nil
}
