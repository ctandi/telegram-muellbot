// Package srh is the adapter for Stadtreinigung Hamburg (SRH),
// https://www.stadtreinigung.hamburg/abfuhrkalender. It covers the whole city of Hamburg
// with one data source (PLAN.md §3.2).
//
// # What the website really does (checked live on 2026-12-14, 11 requests)
//
//   - Address search: POST
//     https://www.stadtreinigung.hamburg/abfuhrkalender?tx_srh_pickups[action]=addresses&tx_srh_pickups[controller]=PickUps&type=10002
//     as multipart form data with tx_srh_pickups[street]=<prefix> and tx_srh_pickups[limit]=10.
//     The answer is JSON: a list of streets, each with its id and ALL its house numbers:
//     [{"id":5316,"asId":5316,"name":"Rathausmarkt","hnIds":[{"hnId":373949,"name":"3",...},...]}].
//     Checked behaviour: the match is a PREFIX match on the street name, case-insensitive,
//     "ö" works as typed ("Mönckebergstr" finds "Mönckebergstraße", so "str" is a good
//     prefix for both "Str." and "straße"). "limit" counts STREETS (10), not house numbers
//     (Mönckebergstraße came back with 14). Fewer than 3 characters and an unknown prefix
//     both return "[]" (HTTP 200). No cookie, token or session is needed.
//     The list only holds the house numbers SRH has a bin schedule for: the Rathaus itself,
//     "Rathausmarkt 1", is NOT in it (3, 4, 5, 7, 19, "o. Nr." and "Pavillon 3" are).
//     The JSON has no district or postal code, so two streets with the same name could not
//     be told apart by the user (Hamburg keeps street names unique, we never saw a clash).
//   - Dates: GET https://backend.stadtreinigung.hamburg/kalender/abholtermine.ics?hnIds=<hnId>
//     returns an ICS file for about 4 months (2026-12-14 to 2027-04-13, 81 events for one
//     address). Each VEVENT is an all-day event
//     "DTSTART;TZID=Europe/Berlin;VALUE=DATE:20261214" with SUMMARY "Abfuhr blaue
//     Papiertonne" and the machine-readable header-like property X-SRH-CONTAINER-TYPE
//     (seen: black, blue, yellow, christmas; green and leaf are known from the PLAN but did
//     not occur for our addresses). Two events can fall on the same day (blue and yellow).
//   - An unknown hnId returns HTTP 200 with a valid but EMPTY calendar (header only, not
//     even a VTIMEZONE). That is why an empty calendar is an error (ErrNoPickups) here and
//     never "no pickups": a changed website would look the same.
//   - hnId=1 is a real address (a private house), not an invalid one: use a huge number such
//     as 999999999 to get the empty calendar.
//   - Rate limit: the answers carry "x-ratelimit-limit: 30". "x-ratelimit-remaining" was 29
//     after every request even when they came 2 to 40 seconds apart, so the window is short
//     (likely about a minute). We stay far below it anyway (see Politeness).
//   - Caching headers: the ICS answers carry "cache-control: max-age=43200, public" (12 h)
//     and "REFRESH-INTERVAL PT720M"; the search answers "no-store".
//
// # Holiday shifts: NOT recognisable
//
// SRH does not mark pickups that were moved because of a public holiday. All 81 events of
// our test address have the same DESCRIPTION ("Die Abholung erfolgt ab 6:00 Uhr") and no other
// property differs. There are simply no events on 25./26. December or 1 January, and a few
// extra events on other days (for example a Saturday, 2026-12-19). So Pickup.Shifted is
// always false for SRH. The dates themselves are right, which is what the reminder needs.
//
// # Batching (checked, deliberately NOT built)
//
// The ICS endpoint accepts several ids: ?hnIds=117368,117271 returned the events of both
// addresses in ONE calendar (48 events). But an event carries no hnId. The only thing that
// tells them apart is LOCATION ("Mönckebergstraße 1" / "Mönckebergstraße 3"), a text that
// is not guaranteed to be unique (two hnIds with the same label, or "o. Nr." entries).
// So combined calendars cannot be split back reliably. Fetch asks for one id at a time.
//
// # What identifies a schedule (the Key)
//
// The hnId (Hausnummern-ID) is the unit SRH itself calculates the schedule for, so the Key
// is "srh:<hnId>" and Params is {"hnId": "<hnId>"}. Neighbours with the same dates still
// get their own Key (SRH gives no hint which hnIds share a route).
//
// # Politeness
//
// Every request carries the User-Agent "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"
// and at most one request per second leaves the adapter (Options.MinInterval), no matter how
// many goroutines call it. Street prefix searches are cached for 24 hours (also the empty
// ones). Answers are size-limited. The adapter never logs addresses, street names or typed
// text, and its error messages do not contain them either.
package srh

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/ics"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// ProviderID is the value of Address.Provider and the prefix of every Key.
const ProviderID = "srh"

// DefaultSearchURL is the TYPO3 page that answers the address search.
const DefaultSearchURL = "https://www.stadtreinigung.hamburg/abfuhrkalender"

// DefaultICSURL is the calendar backend. It is a different host, so tests (and, if SRH ever
// moves it, the operator) can point it elsewhere without touching the search address.
const DefaultICSURL = "https://backend.stadtreinigung.hamburg/kalender/abholtermine.ics"

// UserAgent identifies us to the website, with a way to reach the project.
const UserAgent = "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"

// searchCacheTTL: the street list changes rarely; PLAN.md §3.5 caches Hamburg prefix searches
// for 24 hours.
const searchCacheTTL = 24 * time.Hour

// minPrefix is the shortest search text the website answers (it returns "[]" below that).
// Checking it here saves a request that can only come back empty.
const minPrefix = 3

// maxBody stops a misbehaving server from filling our memory. Real answers are 1 to 40 KB.
const maxBody = 4 << 20

// city is the only city this provider serves; it is shown in labels and statistics.
const city = "Hamburg"

var (
	// ErrUnexpectedPage means SRH answered, but the answer no longer looks the way this
	// adapter expects (not JSON, not a calendar, far too large). The website changed:
	// someone has to look at it.
	ErrUnexpectedPage = errors.New("srh: unexpected answer")
	// ErrNoPickups means the calendar contained no dates at all. SRH answers an unknown
	// hnId exactly like that, so this is also the "address no longer exists" signal. It is
	// treated as an error and never as "this address has no pickups".
	ErrNoPickups = errors.New("srh: calendar without pickup dates")
	// ErrRateLimited means SRH answered HTTP 429. The caller should back off for a while.
	ErrRateLimited = errors.New("srh: rate limit reached")
)

// Options configures an Adapter. Every field is optional.
type Options struct {
	BaseURL     string               // address search page, default DefaultSearchURL; tests point it at a local server
	ICSURL      string               // calendar backend, default DefaultICSURL
	HTTPClient  *http.Client         // default: 30 s timeout
	Cache       provider.StreetCache // nil: no caching of prefix searches
	Now         func() time.Time     // default time.Now; used for cache expiry
	MinInterval time.Duration        // minimum gap between requests; 0 = 1 s, negative = none (tests)
}

// Adapter implements provider.Provider for Stadtreinigung Hamburg. It is safe for concurrent use.
type Adapter struct {
	baseURL string
	icsURL  string
	client  *http.Client
	cache   provider.StreetCache
	now     func() time.Time
	minGap  time.Duration

	mu   sync.Mutex // serialises requests and holds last
	last time.Time
}

var _ provider.Provider = (*Adapter)(nil)

// New creates the adapter.
func New(o Options) *Adapter {
	a := &Adapter{baseURL: o.BaseURL, icsURL: o.ICSURL, client: o.HTTPClient, cache: o.Cache, now: o.Now, minGap: o.MinInterval}
	if a.baseURL == "" {
		a.baseURL = DefaultSearchURL
	}
	if a.icsURL == "" {
		a.icsURL = DefaultICSURL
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
		return "Stadtreinigung Hamburg (city cleaning)"
	}
	return "Stadtreinigung Hamburg"
}

// street is one street of SRH's list with all its house numbers. It is also the format of
// the cache entries, so the JSON tags here are ours and not SRH's.
type street struct {
	ID    int64         `json:"id"`
	Name  string        `json:"name"`
	House []houseNumber `json:"house"`
}

// houseNumber is one entry of a street: a number like "12a", or text such as "o. Nr.".
type houseNumber struct {
	HnID int64  `json:"hnId"`
	Name string `json:"name"`
}

// Resolve matches the street the user confirmed (spelled the way the street index spells it)
// and the house number against SRH's own list.
//
//   - 0 candidates: SRH does not know the street. The bot then calls SearchStreets.
//   - 1 candidate: resolved. The Address is complete (Key and Params set). One special case: if
//     SRH lists the street with exactly ONE house number and it is not the one asked for, that
//     single entry is returned, and its Label shows SRH's number, so the confirm screen reveals
//     the difference.
//   - several candidates: either the street name exists more than once or the number is
//     listed more than once (labels get "(Variante n)" to tell them apart), or the street is
//     known but the house number is not in SRH's list. Then the candidates are all house
//     numbers of that street, numbers first (1, 2, 12, 12a), texts like "o. Nr." last.
//
// If the street is not found under the spelling the index gave, a few variants are tried
// before giving up (see searchVariants), at most a handful of requests.
func (a *Adapter) Resolve(ctx context.Context, _ coverage.Area, addr provider.NormalizedAddress) ([]provider.Address, error) {
	num := strings.TrimSpace(addr.HouseNumber)
	if num == "" {
		return nil, errors.New("srh: house number is missing")
	}
	matched, err := a.streetsNamed(ctx, addr.Street)
	if err != nil || len(matched) == 0 {
		return nil, err
	}

	type entry struct {
		s street
		h houseNumber
	}
	var exact, all []entry
	for _, s := range matched {
		for _, h := range s.House {
			if h.HnID <= 0 {
				continue
			}
			all = append(all, entry{s, h})
			if sameHouseNumber(h.Name, num, addr.Suffix) {
				exact = append(exact, entry{s, h})
			}
		}
	}
	pick := exact
	if len(pick) == 0 {
		pick = all
		sort.SliceStable(pick, func(i, j int) bool { return houseLess(pick[i].h.Name, pick[j].h.Name) })
	}
	if len(pick) == 0 {
		return nil, nil // a street without any house number can't be used
	}
	out := make([]provider.Address, 0, len(pick))
	labels := map[string]int{}
	for _, e := range pick {
		l := fmt.Sprintf("%s %s, %s", e.s.Name, e.h.Name, city)
		labels[l]++
		out = append(out, newAddress(e.h.HnID, l))
	}
	// Equal labels would give the user two identical buttons. SRH offers nothing better
	// (no district in the data), so number them.
	seen := map[string]int{}
	for i := range out {
		if labels[out[i].Label] > 1 {
			seen[out[i].Label]++
			out[i].Label = fmt.Sprintf("%s (Variante %d)", out[i].Label, seen[out[i].Label])
		}
	}
	return out, nil
}

// newAddress builds the final Address for one hnId.
func newAddress(hnID int64, label string) provider.Address {
	id := strconv.FormatInt(hnID, 10)
	return provider.Address{
		Provider: ProviderID,
		Key:      ProviderID + ":" + id,
		Params:   map[string]string{"hnId": id},
		Label:    label,
		City:     city,
	}
}

// NextStep has nothing to ask for Hamburg: the house number alone fixes the schedule. It
// checks that the address belongs to this provider and returns it as final. No network access.
func (a *Adapter) NextStep(_ context.Context, _ coverage.Area, addr provider.Address, _ []provider.Answer) (provider.Step, provider.Address, error) {
	id, err := hnIDOf(addr)
	if err != nil {
		return provider.Step{}, addr, err
	}
	out := addr
	out.Provider = ProviderID
	out.Key = ProviderID + ":" + id
	if out.City == "" {
		out.City = city
	}
	return provider.Step{Kind: provider.StepDone}, out, nil
}

// SearchStreets is the "Nicht dabei" fallback: SRH's own prefix search. Queries shorter than
// 3 characters give nothing, because the website answers nothing for them either. It returns
// each street name once, spelled as SRH spells it (at most 10, the website's own limit).
func (a *Adapter) SearchStreets(ctx context.Context, _ coverage.Area, query string) ([]string, error) {
	for _, prefix := range searchVariants(query) {
		list, err := a.streetsForPrefix(ctx, prefix)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			continue
		}
		seen := map[string]bool{}
		var out []string
		for _, s := range list {
			if s.Name != "" && !seen[s.Name] {
				seen[s.Name] = true
				out = append(out, s.Name)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, nil
}

// Fetch loads the pickup dates of one resolved address: one request, about 4 months ahead.
// An empty calendar is ErrNoPickups (SRH answers an unknown hnId that way).
func (a *Adapter) Fetch(ctx context.Context, addr provider.Address) ([]provider.Pickup, error) {
	id, err := hnIDOf(addr)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.icsURL+"?hnIds="+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/calendar")
	body, err := a.do(req)
	if err != nil {
		return nil, err
	}
	pickups, err := parseCalendar(body)
	if err != nil {
		return nil, err
	}
	if len(pickups) == 0 {
		return nil, ErrNoPickups
	}
	return pickups, nil
}

// hnIDOf reads and checks the hnId of an address. Only digits are accepted: the value ends up
// in a URL, and a stored address that was damaged must not send odd requests.
func hnIDOf(addr provider.Address) (string, error) {
	id := strings.TrimSpace(addr.Params["hnId"])
	if id == "" || len(id) > 12 {
		return "", errors.New("srh: address has no usable hnId")
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return "", errors.New("srh: address has no usable hnId")
		}
	}
	return id, nil
}

// streetsNamed finds the streets whose name equals the given one after normalisation
// ("Musterstr." = "Musterstraße"). It tries the search variants in order and stops at the
// first one that contains the street.
func (a *Adapter) streetsNamed(ctx context.Context, name string) ([]street, error) {
	want := streets.Key(name)
	if want == "" {
		return nil, nil
	}
	for _, prefix := range searchVariants(name) {
		list, err := a.streetsForPrefix(ctx, prefix)
		if err != nil {
			return nil, err
		}
		var found []street
		for _, s := range list {
			if streets.Key(s.Name) == want {
				found = append(found, s)
			}
		}
		if len(found) > 0 {
			return found, nil
		}
	}
	return nil, nil
}

// The two endings in which the street index and SRH may disagree. The prefix "str" matches
// "Straße", "Strasse" and "Str." on SRH's side alike, so a stem + "str" prefix finds the
// street whichever way SRH writes it (checked live: "Mönckebergstr" finds "Mönckebergstraße").
var (
	strEnding = regexp.MustCompile(`(?i)^(.*?)([\s-]*)(straße|strasse|street|str\.?)$`)
	plEnding  = regexp.MustCompile(`(?i)^(.*?)([\s-]*)(platz|pl\.?)$`)
)

// searchVariants lists the search texts to try for a street, best first, without repeats and
// without anything shorter than 3 characters (the website's minimum):
//
//  1. the name as given, without a trailing dot ("Musterstr." -> "Musterstr")
//  2. for "...straße/str./strasse": stem + "str", with and without the separator
//     ("Muster Str." -> "Muster str", "Musterstr")
//  3. the same for "...platz/pl." with "pl"
//  4. the bare stem ("Muster"), the broadest and last resort. The website returns at most
//     10 streets, so this can miss, but it still costs only one request.
//
// The candidates are always checked against the exact normalised name afterwards, so a
// broad search never produces a wrong match.
func searchVariants(name string) []string {
	s := strings.Join(strings.Fields(name), " ")
	s = strings.TrimRight(s, ".")
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len([]rune(v)) < minPrefix {
			return
		}
		for _, o := range out {
			if strings.EqualFold(o, v) {
				return
			}
		}
		out = append(out, v)
	}
	add(s)
	var stems []string
	for _, e := range []struct {
		re  *regexp.Regexp
		end string
	}{{strEnding, "str"}, {plEnding, "pl"}} {
		m := e.re.FindStringSubmatch(strings.TrimSpace(name))
		if m == nil || strings.TrimSpace(m[1]) == "" {
			continue
		}
		stem, sep := strings.TrimSpace(m[1]), m[2]
		if sep != "" {
			add(stem + " " + e.end)
		}
		add(stem + e.end)
		stems = append(stems, stem)
	}
	for _, stem := range stems { // last resort, after all endings were handled
		add(stem)
	}
	return out
}

// sameHouseNumber compares SRH's house number text ("12a", "12 a", "o. Nr.") with the number
// and suffix of the confirmed address.
func sameHouseNumber(srh, number, suffix string) bool {
	n, s, ok := splitHouseNumber(srh)
	if !ok {
		return false
	}
	wantN, wantS, ok := splitHouseNumber(number + suffix)
	if !ok {
		return false
	}
	return n == wantN && s == wantS
}

var houseRE = regexp.MustCompile(`^0*(\d+)([a-z]?)$`)

// splitHouseNumber returns the number without leading zeros and the lower-case suffix letter.
// ok is false for texts that are not "number [letter]" ("o. Nr.", "Pavillon 3").
func splitHouseNumber(s string) (number, suffix string, ok bool) {
	s = strings.ToLower(strings.Join(strings.Fields(s), ""))
	m := houseRE.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// houseLess sorts "1, 2, 12, 12a, 12b" numerically and puts texts after the numbers.
func houseLess(a, b string) bool {
	an, as, aok := splitHouseNumber(a)
	bn, bs, bok := splitHouseNumber(b)
	switch {
	case aok && bok:
		ai, _ := strconv.Atoi(an)
		bi, _ := strconv.Atoi(bn)
		if ai != bi {
			return ai < bi
		}
		return as < bs
	case aok != bok:
		return aok
	}
	return false // two texts keep the order SRH gave them (SliceStable)
}

// ---- requests ---------------------------------------------------------------------------

// pace waits until at least minGap has passed since the previous request. The mutex is held
// while waiting, so requests also never overlap.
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

// do sends one request politely and returns the body of a 200 answer.
func (a *Adapter) do(req *http.Request) ([]byte, error) {
	release, err := a.pace(req.Context())
	if err != nil {
		return nil, err
	}
	defer release()
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept-Language", "de")
	resp, err := a.client.Do(req)
	if err != nil {
		// Go's error text contains the whole URL, which for the calendar holds the hnId
		// (an address). Keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("srh: request failed: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, ErrRateLimited
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("srh: unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("srh: reading the answer failed: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("srh: answer too large: %w", ErrUnexpectedPage)
	}
	return body, nil
}

// searchRequest builds the POST of the address search. The brackets in the query string are
// written literally, exactly as the website's own page and our live checks send them.
func (a *Adapter) searchRequest(ctx context.Context, prefix string) (*http.Request, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("tx_srh_pickups[street]", prefix)
	_ = w.WriteField("tx_srh_pickups[limit]", "10")
	if err := w.Close(); err != nil {
		return nil, err
	}
	const query = "?tx_srh_pickups[action]=addresses&tx_srh_pickups[controller]=PickUps&type=10002"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+query, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	return req, nil
}

// streetsForPrefix returns SRH's answer for one prefix, from the cache when it is younger
// than 24 hours. If the website fails and an older copy exists, the old copy is better than
// an error: street lists almost never change.
func (a *Adapter) streetsForPrefix(ctx context.Context, prefix string) ([]street, error) {
	prefix = strings.TrimSpace(prefix)
	if len([]rune(prefix)) < minPrefix {
		return nil, nil
	}
	// The website ignores case, so "rath" and "Rath" share one cache entry. Note that the
	// scope (the prefix) lands in our own database table street_cache and nowhere else.
	scope := "prefix:" + strings.ToLower(prefix)
	var stale []street
	haveStale := false
	if a.cache != nil {
		data, at, ok, err := a.cache.GetStreetCache(ctx, ProviderID, scope)
		if err == nil && ok {
			var list []street
			if json.Unmarshal([]byte(data), &list) == nil {
				if a.now().Sub(time.Unix(at, 0)) < searchCacheTTL {
					return list, nil
				}
				stale, haveStale = list, true
			}
		}
	}
	var list []street
	req, err := a.searchRequest(ctx, prefix)
	if err == nil {
		var body []byte
		if body, err = a.do(req); err == nil {
			list, err = parseSearch(body)
		}
	}
	if err != nil {
		if haveStale {
			return stale, nil
		}
		return nil, err
	}
	if a.cache != nil {
		if data, err := json.Marshal(list); err == nil {
			// A failing cache write must not fail the user's request.
			_ = a.cache.PutStreetCache(ctx, ProviderID, scope, string(data), a.now().Unix())
		}
	}
	return list, nil
}

// ---- parsing ----------------------------------------------------------------------------

// parseSearch reads the JSON of the address search. "[]" is a normal answer (nothing found);
// anything that is not a JSON list means the website changed.
func parseSearch(body []byte) ([]street, error) {
	var raw []struct {
		ID    int64  `json:"id"`
		AsID  int64  `json:"asId"`
		Name  string `json:"name"`
		HnIDs []struct {
			HnID int64  `json:"hnId"`
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"hnIds"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(body), &raw); err != nil {
		return nil, fmt.Errorf("srh: search answer is not the expected JSON list: %w", ErrUnexpectedPage)
	}
	out := make([]street, 0, len(raw))
	for _, r := range raw {
		if strings.TrimSpace(r.Name) == "" {
			continue
		}
		s := street{ID: r.AsID, Name: strings.TrimSpace(r.Name)}
		if s.ID == 0 {
			s.ID = r.ID
		}
		for _, h := range r.HnIDs {
			id := h.HnID
			if id == 0 {
				id = h.ID
			}
			if id > 0 && strings.TrimSpace(h.Name) != "" {
				s.House = append(s.House, houseNumber{HnID: id, Name: strings.TrimSpace(h.Name)})
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// containerTypes maps SRH's X-SRH-CONTAINER-TYPE to our waste types. Anything else becomes
// waste.Other with the raw label kept: unknown values must never break us (PLAN.md §3.1).
var containerTypes = map[string]waste.Type{
	"black":     waste.Residual,
	"green":     waste.Bio,
	"blue":      waste.Paper,
	"yellow":    waste.Packaging,
	"leaf":      waste.Leaves,
	"christmas": waste.ChristmasTree,
}

// classifyByTitle is the fallback if an event has no X-SRH-CONTAINER-TYPE at all. It looks at
// the SUMMARY ("Abfuhr blaue Papiertonne"), so a missing property degrades gracefully.
func classifyByTitle(summary string) waste.Type {
	l := strings.ToLower(summary)
	switch {
	case strings.Contains(l, "restm"):
		return waste.Residual
	case strings.Contains(l, "bio"):
		return waste.Bio
	case strings.Contains(l, "papier"):
		return waste.Paper
	case strings.Contains(l, "wertstoff"), strings.Contains(l, "gelb"):
		return waste.Packaging
	case strings.Contains(l, "weihnachts"):
		return waste.ChristmasTree
	case strings.Contains(l, "laub"):
		return waste.Leaves
	}
	return waste.Other
}

// parseCalendar reads SRH's ICS. The shared ics package returns the day and the SUMMARY but
// not custom properties, and the waste type lives in the custom X-SRH-CONTAINER-TYPE. So the
// file is cut into its VEVENTs first, the container type is read from each, and every VEVENT
// then goes through the shared parser on its own. That keeps one event's property from ever
// being attached to another event.
func parseCalendar(raw []byte) ([]provider.Pickup, error) {
	if !bytes.Contains(raw, []byte("BEGIN:VCALENDAR")) {
		return nil, fmt.Errorf("srh: answer is not a calendar: %w", ErrUnexpectedPage)
	}
	var (
		out       []provider.Pickup
		inEvent   bool
		chunk     []string
		container string
	)
	flush := func() {
		text := "BEGIN:VCALENDAR\n" + strings.Join(chunk, "\n") + "\nEND:VCALENDAR\n"
		events := ics.ParseBytes([]byte(text), nil)
		if len(events) != 1 {
			return // no usable DTSTART: skipped, like the shared parser does
		}
		e := events[0]
		label := strings.TrimSpace(e.Summary)
		raw := strings.TrimSpace(container)
		if label == "" && raw == "" {
			return
		}
		typ, known := containerTypes[strings.ToLower(raw)]
		switch {
		case known:
		case raw == "":
			typ = classifyByTitle(label)
		default:
			typ = waste.Other
		}
		if label == "" {
			label = raw
		}
		// Shifted stays false: SRH does not mark holiday shifts (see the package comment).
		out = append(out, provider.Pickup{Day: e.Day, Type: typ, RawLabel: label})
	}
	for _, line := range unfoldLines(raw) {
		switch {
		case strings.EqualFold(line, "BEGIN:VEVENT"):
			inEvent, chunk, container = true, []string{line}, ""
		case strings.EqualFold(line, "END:VEVENT"):
			if inEvent {
				chunk = append(chunk, line)
				flush()
			}
			inEvent = false
		case inEvent:
			chunk = append(chunk, line)
			if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.SplitN(name, ";", 2)[0], "X-SRH-CONTAINER-TYPE") {
				container = value
			}
		}
	}
	return mergePickups(out), nil
}

// unfoldLines splits an ICS into logical lines: CRLF, LF and CR are all accepted, and a line
// that continues after a break (next line starts with space or tab) is joined.
func unfoldLines(data []byte) []string {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if len(l) > 0 && (l[0] == ' ' || l[0] == '\t') && len(lines) > 0 {
			lines[len(lines)-1] += l[1:]
			continue
		}
		lines = append(lines, l)
	}
	return lines
}

// mergePickups removes exact duplicates (same day and bin type) and sorts by day, then type.
// Unknown types stay apart by label so two different unknown bins don't swallow each other.
func mergePickups(in []provider.Pickup) []provider.Pickup {
	type key struct {
		day   string
		typ   waste.Type
		other string
	}
	seen := map[key]bool{}
	var out []provider.Pickup
	for _, p := range in {
		k := key{day: p.Day, typ: p.Type}
		if p.Type == waste.Other {
			k.other = p.RawLabel
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Type < out[j].Type
	})
	return out
}
