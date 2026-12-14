// Package alba is the adapter for ALBA Braunschweig, the company that empties the
// residual-waste, organic-waste and packaging (LVP) bins in Braunschweig and, for
// some households, the paper bin (PLAN.md §3.3). The blue paper bin of the private
// firm Cederbaum is NOT in ALBA's calendar; that is a separate provider.
//
// # What the website really does (checked live on 2026-12-14)
//
// One TYPO3 endpoint, https://alba-bs.de/service/abfuhrtermine/ajax-kalender.html,
// answers GET requests. All parameters are wrapped as
// tx_mfabfallkalender_mfabfallkalender[name]=value. No session, cookie or cHash
// is needed (we tested the calls without cHash, although the links on ALBA's own
// pages carry one):
//
//   - action=ajaxlist, controller=Abfallkalender, mf-trash-search=<text> returns
//     a complete HTML page (not a fragment). The street links are
//     <a class="mf-trash-street">, their href carries the exact street spelling
//     as mf-trash-strasse. Searching the full name "Altstadtmarkt" works. With no
//     result the page says "Leider wurde keine passende Adresse gefunden."
//   - action=hnrlist, mf-trash-strasse=<street> returns the house numbers as
//     <a class="mf-trash-street-nr">. The number and the suffix are NOT attributes
//     of the link but parameters inside its href (mf-trash-hausnr and
//     mf-trash-hausnrzusatz); the text is only a display label.
//   - action=makeical, mf-trash-strasse, mf-trash-hausnr, mf-trash-hausnrzusatz and
//     mf-trash-thisyear=<YYYY> returns an ICS file (Content-Type text/calendar)
//     for ONE calendar year. Labels: "Restmüll Abholung", "Biotonne Abholung",
//     "Altpapier Abholung", "LVP Abholung". The file has LF line ends, no UID,
//     DTEND equal to DTSTART, and one event PER CONTAINER: Altstadtmarkt 7 has two
//     residual-waste bins, so each of its dates appears twice (143 events, 91
//     different date/type pairs). We deduplicate by (date, type).
//   - robots.txt asks for "Crawl-delay: 240". See "Politeness".
//
// On 2026-12-14 ALBA already delivered the calendar for 2027 (the same address
// returned 143 events). Whether it does so every year, or generates any year on
// demand, is not known. The adapter does not rely on it: the next year is only
// fetched around New Year and an empty or failing next year is not an error.
//
// # What identifies a schedule (the Key)
//
// ALBA has no IDs. The schedule of a house depends on its street, house number
// and suffix, so
//
//	alba_bs:<street lower-cased>|<house number><suffix lower-cased>
//	e.g. alba_bs:altstadtmarkt|7
//
// The street is ALBA's spelling (not the street index's), so two users who type
// "Str." and "straße" end up with the same Key. Params hold what Fetch needs to
// rebuild the request: "strasse" (ALBA's exact spelling), "hausnr", "hausnrzusatz".
//
// # Politeness
//
// Every request carries the User-Agent "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)".
// Because of the crawl delay of 240 s the refresh code spaces its background
// fetches at that rate itself (PLAN.md §3.5). The adapter's own gap
// (Options.MinInterval, default 1 s) only protects against a burst from the
// interactive wizard, and holds no matter how many goroutines call it. A search
// result list is cached for 24 h. The adapter never logs addresses, street names
// or typed text, its errors never contain a URL (a URL would contain the address),
// and the cache keys are hashes, so typed text is not stored either.
package alba

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// ProviderID is the value of Address.Provider and the prefix of every Key.
const ProviderID = "alba_bs"

// DefaultURL is ALBA's calendar endpoint.
const DefaultURL = "https://alba-bs.de/service/abfuhrtermine/ajax-kalender.html"

// UserAgent identifies us to the website, with a way to reach the project.
const UserAgent = "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"

// city is the only city ALBA serves; it goes into labels and statistics.
const city = "Braunschweig"

// searchCacheTTL: PLAN.md §3.5 caches Braunschweig prefix searches for 24 h.
const searchCacheTTL = 24 * time.Hour

// maxBody stops a misbehaving server from filling our memory. Real answers are 15-35 KB.
const maxBody = 4 << 20

// maxSearchResults limits what SearchStreets hands to the bot.
const maxSearchResults = 50

var (
	// ErrUnexpectedPage means ALBA answered, but the page no longer looks the way
	// this adapter expects. The website changed: someone has to look at it.
	ErrUnexpectedPage = errors.New("alba: unexpected page layout")
	// ErrNoPickups means the calendar of the current year has no events. That is
	// an error and never "this address has no pickups", because a changed website
	// or a wrong address would look exactly the same.
	ErrNoPickups = errors.New("alba: no pickup dates found")
)

// Options configures an Adapter. Every field is optional.
type Options struct {
	BaseURL     string               // default DefaultURL; tests point it at a local server
	HTTPClient  *http.Client         // default: 30 s timeout
	Cache       provider.StreetCache // nil: no caching of search results
	Now         func() time.Time     // default time.Now; decides which years Fetch loads, and cache expiry
	MinInterval time.Duration        // minimum gap between requests; 0 = 1 s, negative = none (tests)
}

// Adapter implements provider.Provider for ALBA Braunschweig. It is safe for concurrent use.
type Adapter struct {
	baseURL string
	client  *http.Client
	cache   provider.StreetCache
	now     func() time.Time
	minGap  time.Duration
	berlin  *time.Location

	mu   sync.Mutex // serialises requests and holds last
	last time.Time
}

var _ provider.Provider = (*Adapter)(nil)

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
	// "Which year is it" must follow the wall clock of Braunschweig, otherwise a
	// server running in UTC would switch years an hour too early or late. Without
	// time zone data in the container we fall back to UTC.
	a.berlin, _ = time.LoadLocation("Europe/Berlin")
	if a.berlin == nil {
		a.berlin = time.UTC
	}
	return a
}

// ID implements provider.Provider.
func (a *Adapter) ID() string { return ProviderID }

// DisplayName implements provider.Provider.
func (a *Adapter) DisplayName(lang string) string {
	if lang == "en" {
		return "ALBA Braunschweig (waste collection)"
	}
	return "ALBA Braunschweig (Abfallentsorgung)"
}

// Resolve matches the street and house number the user confirmed against ALBA's
// lists. The street arrives spelled like the street index (OpenStreetMap), which
// can differ from ALBA ("Str." / "straße"), so the search is tried with a few
// variants and the answers are compared with streets.Key, which treats the
// spellings as equal.
//
//   - 0 results: ALBA does not know the street (the bot then offers SearchStreets).
//   - 1 result: resolved, the Label ends with ", Braunschweig".
//   - several: either several ALBA streets match equally and the number is in more
//     than one of them, or the number is missing from ALBA's list (or was not
//     given): then the candidates are ALL house numbers of the street, labelled
//     "Altstadtmarkt 12a", and the user picks one.
func (a *Adapter) Resolve(ctx context.Context, area coverage.Area, addr provider.NormalizedAddress) ([]provider.Address, error) {
	street := cleanSpace(addr.Street)
	if street == "" {
		return nil, errors.New("alba: street is missing")
	}
	matches, err := a.findStreets(ctx, street)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, nil
	}
	nr := strings.TrimSpace(addr.HouseNumber)
	suffix := normSuffix(addr.Suffix)
	var all, hits []houseNumber
	for _, s := range matches {
		list, err := a.houseNumbers(ctx, s)
		if err != nil {
			return nil, err
		}
		for _, h := range list {
			all = append(all, h)
			if nr != "" && h.Nr == nr && normSuffix(h.Zusatz) == suffix {
				hits = append(hits, h)
			}
		}
	}
	switch {
	case len(hits) == 1:
		return []provider.Address{addressOfFinal(addressOf(hits[0]))}, nil
	case len(hits) > 1:
		return addressesOf(hits), nil
	}
	return addressesOf(all), nil
}

// NextStep normally has nothing to ask: street and house number already identify
// the schedule, so the result is StepDone with the final Address. The one exception
// is an Address without a house number (never produced by Resolve, but a stored
// session could hold one): then the house numbers are offered as a StepChoice
// "hausnr", and the second call, with the Answer, needs no network access.
func (a *Adapter) NextStep(ctx context.Context, area coverage.Area, addr provider.Address, answers []provider.Answer) (provider.Step, provider.Address, error) {
	p := addr.Params
	if strings.TrimSpace(p["strasse"]) == "" {
		return provider.Step{}, addr, errors.New("alba: address parameters are incomplete")
	}
	if strings.TrimSpace(p["hausnr"]) == "" {
		for _, ans := range answers {
			if ans.StepID == "hausnr" {
				if nr, z, ok := strings.Cut(ans.OptionID, "|"); ok && strings.TrimSpace(nr) != "" {
					return provider.Step{Kind: provider.StepDone}, addressOfFinal(addressOf(houseNumber{Street: p["strasse"], Nr: nr, Zusatz: z})), nil
				}
			}
		}
		list, err := a.houseNumbers(ctx, p["strasse"])
		if err != nil {
			return provider.Step{}, addr, err
		}
		if len(list) == 0 {
			return provider.Step{}, addr, provider.ErrNotFound
		}
		opts := make([]provider.Option, 0, len(list))
		for _, h := range list {
			opts = append(opts, provider.Option{ID: h.Nr + "|" + h.Zusatz, Label: h.Street + " " + h.Nr + h.Zusatz})
		}
		return provider.Step{Kind: provider.StepChoice, ID: "hausnr", Options: opts}, addr, nil
	}
	final := addressOfFinal(addressOf(houseNumber{Street: p["strasse"], Nr: p["hausnr"], Zusatz: p["hausnrzusatz"]}))
	return provider.Step{Kind: provider.StepDone}, final, nil
}

// SearchStreets is the "Nicht dabei" fallback: ALBA's own prefix search. ALBA
// needs at least 3 characters; with fewer there is nothing to search and the
// answer is empty (not an error). Returns the street names as ALBA spells them.
func (a *Adapter) SearchStreets(ctx context.Context, area coverage.Area, query string) ([]string, error) {
	q := cleanSpace(query)
	if letterCount(q) < 3 {
		return nil, nil
	}
	names, err := a.searchList(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(names) > maxSearchResults {
		names = names[:maxSearchResults]
	}
	return names, nil
}

// Fetch loads the dates of one address: the ICS of the current year, and around
// New Year a second one:
//
//   - December: the next year, which ALBA may or may not have published yet.
//   - 1 to 7 January: the previous year, because a collection moved by the holidays
//     can still be listed in last year's file.
//
// The current year must have events, otherwise Fetch fails with ErrNoPickups. The
// second year is a bonus: when it is empty or fails, Fetch still succeeds.
func (a *Adapter) Fetch(ctx context.Context, addr provider.Address) ([]provider.Pickup, error) {
	p := addr.Params
	if strings.TrimSpace(p["strasse"]) == "" || strings.TrimSpace(p["hausnr"]) == "" {
		return nil, errors.New("alba: address parameters are incomplete")
	}
	now := a.now().In(a.berlin)
	year := now.Year()
	extra := 0
	switch {
	case now.Month() == time.December:
		extra = year + 1
	case now.Month() == time.January && now.Day() <= 7:
		extra = year - 1
	}

	current, err := a.fetchYear(ctx, p, year)
	if err != nil {
		return nil, err
	}
	if len(current) == 0 {
		return nil, ErrNoPickups
	}
	all := current
	if extra != 0 {
		more, err := a.fetchYear(ctx, p, extra)
		if err != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err == nil {
			all = append(all, more...)
		}
	}
	return mergePickups(all), nil
}

// fetchYear downloads and parses one year's calendar.
func (a *Adapter) fetchYear(ctx context.Context, p map[string]string, year int) ([]provider.Pickup, error) {
	body, err := a.get(ctx, url.Values{
		"action":                {"makeical"},
		"controller":            {"Abfallkalender"},
		"mf-trash-strasse":      {p["strasse"]},
		"mf-trash-hausnr":       {p["hausnr"]},
		"mf-trash-hausnrzusatz": {p["hausnrzusatz"]},
		"mf-trash-thisyear":     {fmt.Sprint(year)},
	})
	if err != nil {
		return nil, err
	}
	return parseICS(body, a.berlin)
}

// ---- addresses ----

// addressOf builds the Address of one house number. The Label has no city (it is
// used on the buttons of a candidate list); finalLabel adds it.
func addressOf(h houseNumber) provider.Address {
	street := strings.TrimSpace(h.Street)
	nr := strings.TrimSpace(h.Nr)
	z := strings.TrimSpace(h.Zusatz)
	return provider.Address{
		Provider: ProviderID,
		Key:      ProviderID + ":" + strings.ToLower(street) + "|" + nr + normSuffix(z),
		Params:   map[string]string{"strasse": street, "hausnr": nr, "hausnrzusatz": z},
		Label:    street + " " + nr + z,
		City:     city,
	}
}

func addressesOf(list []houseNumber) []provider.Address {
	out := make([]provider.Address, 0, len(list))
	for _, h := range list {
		out = append(out, addressOf(h))
	}
	return out
}

func finalLabel(p map[string]string) string {
	return p["strasse"] + " " + p["hausnr"] + p["hausnrzusatz"] + ", " + city
}

// addressOfFinal gives a picked or resolved address its final Label, with the city.
func addressOfFinal(a provider.Address) provider.Address {
	a.Label = finalLabel(a.Params)
	return a
}

// normSuffix compares suffixes the way a person would: "A", "a" and " a " are the same.
func normSuffix(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

func cleanSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// ---- searching ----

// findStreets returns the names (ALBA's spelling) of the streets that equal the
// given one after normalisation. ALBA's search looks for the START of a name (not
// verified: it could also be "contains", which only gives more results), so the
// street index's spelling is tried in a few forms until one finds the street.
// Each failed form costs one request, at most five.
func (a *Adapter) findStreets(ctx context.Context, street string) ([]string, error) {
	want := streets.Key(street)
	for _, q := range searchVariants(street) {
		names, err := a.searchList(ctx, q)
		if err != nil {
			return nil, err
		}
		var found []string
		for _, n := range names {
			if streets.Key(n) == want {
				found = append(found, n)
			}
		}
		if len(found) > 0 {
			return found, nil
		}
	}
	return nil, nil
}

// searchVariants lists the search texts to try, best first, each at least 3 letters:
//  1. the street as it is
//  2. "str." <-> "straße", the most common difference between OpenStreetMap and ALBA
//  3. "St." <-> "Sankt" at the start
//  4. the name without its ending "straße/str." (ALBA may write the ending differently)
//  5. the first three letters (the widest net; the result is filtered afterwards)
func searchVariants(street string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = cleanSpace(s)
		if letterCount(s) < 3 || seen[strings.ToLower(s)] {
			return
		}
		seen[strings.ToLower(s)] = true
		out = append(out, s)
	}
	add(street)

	lower := strings.ToLower(street)
	if len(lower) != len(street) { // exotic capitals change the byte length; keep the slicing below safe
		lower = street
	}
	for _, e := range []string{"straße", "strasse"} {
		if strings.HasSuffix(lower, e) {
			add(street[:len(street)-len(e)] + "str.")
		}
	}
	if strings.HasSuffix(lower, "str.") {
		add(street[:len(street)-4] + "straße")
	} else if strings.HasSuffix(lower, "str") {
		add(street[:len(street)-3] + "straße")
	}

	switch {
	case strings.HasPrefix(lower, "st. "):
		add("Sankt " + street[4:])
	case strings.HasPrefix(lower, "sankt "):
		add("St. " + street[6:])
	}

	stem := street
	for _, e := range []string{"straße", "strasse", "str.", "str"} {
		if strings.HasSuffix(lower, e) {
			stem = strings.TrimRight(street[:len(street)-len(e)], "- ")
			break
		}
	}
	add(stem)

	if r := []rune(street); len(r) > 3 {
		add(string(r[:3]))
	}
	if len(out) > 5 {
		out = out[:5]
	}
	return out
}

func letterCount(s string) int {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}

// searchList runs ajaxlist for a search text, using the 24 h cache. If ALBA fails and
// an older copy exists, the old copy is better than an error: street names almost
// never change. The cache scope is a hash of the text, so the typed text itself
// does not end up in our database.
func (a *Adapter) searchList(ctx context.Context, q string) ([]string, error) {
	sum := sha256.Sum256([]byte(strings.ToLower(q)))
	scope := "search:" + hex.EncodeToString(sum[:8])
	var stale []string
	haveStale := false
	if a.cache != nil {
		data, at, ok, err := a.cache.GetStreetCache(ctx, ProviderID, scope)
		if err == nil && ok {
			var names []string
			if json.Unmarshal([]byte(data), &names) == nil {
				if a.now().Sub(time.Unix(at, 0)) < searchCacheTTL {
					return names, nil
				}
				stale, haveStale = names, true
			}
		}
	}
	body, err := a.get(ctx, url.Values{
		"action":          {"ajaxlist"},
		"controller":      {"Abfallkalender"},
		"mf-trash-search": {q},
	})
	var names []string
	if err == nil {
		names, err = parseStreetList(body)
	}
	if err != nil {
		if haveStale {
			return stale, nil
		}
		return nil, err
	}
	if a.cache != nil {
		if data, err := json.Marshal(names); err == nil {
			// A failing cache write must not fail the user's request.
			_ = a.cache.PutStreetCache(ctx, ProviderID, scope, string(data), a.now().Unix())
		}
	}
	return names, nil
}

// houseNumbers runs hnrlist for a street spelled exactly as ALBA spells it.
func (a *Adapter) houseNumbers(ctx context.Context, street string) ([]houseNumber, error) {
	body, err := a.get(ctx, url.Values{
		"action":           {"hnrlist"},
		"controller":       {"Abfallkalender"},
		"mf-trash-strasse": {street},
	})
	if err != nil {
		return nil, err
	}
	return parseHouseNumbers(body)
}

// ---- HTTP ----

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

// get sends one request. The parameters get ALBA's extension prefix here, so the
// callers only name them.
func (a *Adapter) get(ctx context.Context, params url.Values) ([]byte, error) {
	q := url.Values{}
	for k, vs := range params {
		for _, v := range vs {
			q.Add(paramPrefix+"["+k+"]", v)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, errors.New("alba: could not build the request")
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
		// net/http puts the whole URL into its error, and our URL contains the
		// street and house number. Only the cause is kept.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("alba: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("alba: unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("alba: reading the answer failed: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("alba: answer too large: %w", ErrUnexpectedPage)
	}
	return body, nil
}
