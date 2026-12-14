// Package aha is the adapter for aha Region Hannover (Abfallwirtschaft Region
// Hannover), https://www.aha-region.de/abholtermine/abfuhrkalender. It covers the
// city of Hannover and the 20 other municipalities of the region (PLAN.md §3.4).
//
// # What the website really does (checked live on 2026-12-14)
//
// The page is a TYPO3 form without any API, session or CSRF token:
//
//   - GET  ?gemeinde=<name>&von=<A..Z> returns the street list for one municipality
//     and one starting letter as <select id="strasse">. Each option value looks like
//     "ID@Label@Ortsteil", e.g. "02105@Opernplatz / Mitte@Mitte". Streets without a
//     district have an empty last part ("02799@Tiergartenstr.@"). Umlaut streets are
//     sorted under the plain letter (Östbergweg is under O). There is no Q-page
//     problem: a letter without streets simply returns an empty list.
//   - POST gemeinde, aktuelle_gemeinde, von, strasse (the full option value), hausnr,
//     hausnraddon and anzeigen=Suchen returns the page again. Inside
//     <form id="abfuhrkalender"> it contains the collection point ("Ladeort") either
//     as ONE hidden input name="ladeort" (the normal case) or, if the house number
//     has several, as a <select name="ladeort">. When the house number does not exist
//     there is no ladeort and no result table at all (an empty <p></p> only).
//     The ladeort value has a trailing space ("02105-0001 ") that we keep exactly as
//     received, because it is part of the website's own value.
//   - The same page carries the table.table-abfuhr with the NEXT THREE dates for each
//     bin, and buttons name="ical" value="ICAL Jahresübersicht 2026". The button
//     label contains the year and changes with it, so it is read from the page and
//     never hard-coded. POSTing it together with the form fields returns the ICS file
//     (Content-Type text/calendar) for the rest of that year only.
//
// # What identifies a schedule (the Key)
//
// aha computes the dates per collection point (Ladeort), not per street. The
// Ladeort id is "<street id>-<4 digit number>", for example "02105-0001" for
// Opernplatz 1, and the street ids are unique inside aha's database. So a Ladeort
// is the smallest thing that is guaranteed to have exactly one schedule, and two
// households with the same Ladeort get the same dates. The Key is therefore
//
//	aha:<municipality key>:<ladeort without the trailing space>
//	e.g. aha:hannover:02105-0001
//
// The municipality is included although the street id is already unique: it costs
// nothing and a clash between two municipalities would show someone wrong dates.
// We could not identify anything smaller than a Ladeort, and anything larger (the
// whole street) would be wrong because aha delivers different bin days within one
// street. In practice the Ladeort number follows the house number, so households
// share a Key only when aha itself maps them to the same collection point (for
// example a house with several entrances).
//
// Params stored with the Address (everything Fetch needs): "gemeinde", "von"
// (letter), "strasse" (the full option value), "hausnr", "hausnraddon", "ladeort"
// (exact, with its trailing space).
//
// # Politeness
//
// Every request carries the User-Agent "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"
// and at most one request per second leaves the adapter (Options.MinInterval),
// no matter how many goroutines call it. Street lists are cached for 7 days. The
// adapter never logs addresses, street names or typed text.
package aha

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/ics"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// ProviderID is the value of Address.Provider and the prefix of every Key.
const ProviderID = "aha"

// DefaultURL is the calendar form.
const DefaultURL = "https://www.aha-region.de/abholtermine/abfuhrkalender"

// UserAgent identifies us to the website, with a way to reach the project.
const UserAgent = "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)"

// streetCacheTTL: street lists change rarely; PLAN.md §3.4 refreshes them weekly.
const streetCacheTTL = 7 * 24 * time.Hour

// maxBody stops a misbehaving server from filling our memory. Real pages are ~300 KB.
const maxBody = 4 << 20

var (
	// ErrUnexpectedPage means aha answered, but the page no longer looks the way
	// this adapter expects. The website changed: someone has to look at it.
	ErrUnexpectedPage = errors.New("aha: unexpected page layout")
	// ErrNoPickups means the website delivered no dates at all. That is treated as
	// an error and never as "this address has no pickups", because a layout change
	// would look exactly the same.
	ErrNoPickups = errors.New("aha: no pickup dates found")
)

// Options configures an Adapter. Every field is optional.
type Options struct {
	BaseURL     string               // default DefaultURL; tests point it at a local server
	HTTPClient  *http.Client         // default: 30 s timeout
	Cache       provider.StreetCache // nil: no caching of street lists
	Now         func() time.Time     // default time.Now; used for cache expiry
	MinInterval time.Duration        // minimum gap between requests; 0 = 1 s, negative = none (tests)
}

// Adapter implements provider.Provider for aha. It is safe for concurrent use.
type Adapter struct {
	baseURL string
	client  *http.Client
	cache   provider.StreetCache
	now     func() time.Time
	minGap  time.Duration
	berlin  *time.Location

	mu   sync.Mutex // serialises requests and holds lastReq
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
	// Only used for date-times written in UTC. If the container has no time zone
	// data we fall back to UTC; aha's all-day dates do not need it.
	a.berlin, _ = time.LoadLocation("Europe/Berlin")
	return a
}

// ID implements provider.Provider.
func (a *Adapter) ID() string { return ProviderID }

// DisplayName implements provider.Provider.
func (a *Adapter) DisplayName(lang string) string {
	if lang == "en" {
		return "aha Region Hannover (waste management)"
	}
	return "aha Region Hannover (Abfallwirtschaft)"
}

// Resolve matches the street the user confirmed against aha's own street list.
// It returns the addresses WITHOUT a Key: the Key is only known after NextStep,
// because aha decides the collection point (Ladeort) from the house number.
// Several results mean several streets of the same name in different districts
// (e.g. "Oderstr." in Anderten and Döhren); the district is added to the Label.
func (a *Adapter) Resolve(ctx context.Context, area coverage.Area, addr provider.NormalizedAddress) ([]provider.Address, error) {
	gemeinde, err := gemeindeOf(area, addr.Municipality)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(addr.HouseNumber) == "" {
		return nil, errors.New("aha: house number is missing")
	}
	letter, ok := letterOf(addr.Street)
	if !ok {
		return nil, nil // nothing in aha's list can start with this
	}
	list, err := a.streetsForLetter(ctx, gemeinde, letter)
	if err != nil {
		return nil, err
	}
	want := streets.Key(addr.Street)
	var matches []street
	for _, s := range list {
		if streets.Key(s.Name) == want {
			matches = append(matches, s)
		}
	}
	// TODO: when nothing matches exactly, try streets.MatchNames(names, addr.Street)
	// (fuzzy matching, written by the street-index helper) before giving up.
	out := make([]provider.Address, 0, len(matches))
	suffix := strings.ToLower(strings.TrimSpace(addr.Suffix))
	for _, s := range matches {
		label := fmt.Sprintf("%s %s%s, %s", s.Name, strings.TrimSpace(addr.HouseNumber), suffix, gemeinde)
		if len(matches) > 1 && s.Ortsteil != "" {
			label += " / " + s.Ortsteil
		}
		out = append(out, provider.Address{
			Provider: ProviderID,
			Params: map[string]string{
				"gemeinde":    gemeinde,
				"von":         letter,
				"strasse":     s.Value,
				"hausnr":      strings.TrimSpace(addr.HouseNumber),
				"hausnraddon": suffix,
			},
			Label: label,
			City:  gemeinde,
		})
	}
	return out, nil
}

// NextStep finds out which collection point (Ladeort) belongs to the house number.
//
//   - aha returns one hidden ladeort: nothing to ask, the result is StepDone plus
//     the final Address (Key and Params complete).
//   - aha returns a <select name="ladeort">: a StepChoice with id "ladeort". The
//     option ids are aha's exact values (trailing space included). Call NextStep
//     again with the Answer to get the final Address; that second call needs no
//     network access.
//   - aha returns no ladeort and no table: the house number does not exist there
//     and the error is provider.ErrNotFound.
func (a *Adapter) NextStep(ctx context.Context, area coverage.Area, addr provider.Address, answers []provider.Answer) (provider.Step, provider.Address, error) {
	for _, ans := range answers {
		if ans.StepID == "ladeort" && strings.TrimSpace(ans.OptionID) != "" {
			return provider.Step{Kind: provider.StepDone}, finalize(addr, ans.OptionID), nil
		}
	}
	form, err := searchForm(addr.Params, "")
	if err != nil {
		return provider.Step{}, addr, err
	}
	body, err := a.post(ctx, form)
	if err != nil {
		return provider.Step{}, addr, err
	}
	page, err := parseResultPage(body)
	if err != nil {
		return provider.Step{}, addr, err
	}
	switch {
	case len(page.Ladeorte) > 1:
		opts := make([]provider.Option, 0, len(page.Ladeorte))
		for _, l := range page.Ladeorte {
			opts = append(opts, provider.Option{ID: l.Value, Label: l.Label})
		}
		return provider.Step{Kind: provider.StepChoice, ID: "ladeort", Options: opts}, addr, nil
	case len(page.Ladeorte) == 1:
		return provider.Step{Kind: provider.StepDone}, finalize(addr, page.Ladeorte[0].Value), nil
	case len(page.Pickups) > 0:
		// The page shows dates but no collection point. Never seen live; the street
		// and house number identify the schedule in that case.
		return provider.Step{Kind: provider.StepDone}, finalize(addr, ""), nil
	}
	return provider.Step{}, addr, provider.ErrNotFound
}

// finalize adds the Ladeort and the Key. The value is stored exactly as aha sent
// it; only the Key uses the trimmed form so that a lost trailing space somewhere
// on the way (message buttons, database) cannot create a second schedule.
func finalize(addr provider.Address, ladeort string) provider.Address {
	out := addr
	out.Params = make(map[string]string, len(addr.Params)+1)
	for k, v := range addr.Params {
		out.Params[k] = v
	}
	out.Params["ladeort"] = ladeort
	id := strings.TrimSpace(ladeort)
	if id == "" {
		// Fallback: street id + house number (see NextStep).
		sid, _, _ := strings.Cut(addr.Params["strasse"], "@")
		id = sid + "-" + addr.Params["hausnr"] + addr.Params["hausnraddon"]
	}
	out.Key = ProviderID + ":" + streets.Key(addr.Params["gemeinde"]) + ":" + id
	return out
}

// SearchStreets is the "Nicht dabei" fallback: it searches aha's own street list
// for the letter the query starts with and returns the street names aha spells
// (each name once, even if it exists in several districts).
func (a *Adapter) SearchStreets(ctx context.Context, area coverage.Area, query string) ([]string, error) {
	gemeinde, err := gemeindeOf(area, "")
	if err != nil {
		return nil, err
	}
	letter, ok := letterOf(query)
	if !ok {
		return nil, nil
	}
	list, err := a.streetsForLetter(ctx, gemeinde, letter)
	if err != nil {
		return nil, err
	}
	// TODO: replace this simple prefix/contains search with streets.MatchNames
	// (spelling-tolerant, written by the street-index helper).
	q := streets.Key(query)
	seen := map[string]bool{}
	var prefix, contains []string
	for _, s := range list {
		if seen[s.Name] {
			continue
		}
		k := streets.Key(s.Name)
		switch {
		case strings.HasPrefix(k, q):
			prefix = append(prefix, s.Name)
		case strings.Contains(k, q):
			contains = append(contains, s.Name)
		default:
			continue
		}
		seen[s.Name] = true
	}
	sort.Strings(prefix)
	sort.Strings(contains)
	out := append(prefix, contains...)
	const maxResults = 25
	if len(out) > maxResults {
		out = out[:maxResults]
	}
	return out, nil
}

// Fetch loads the dates of one resolved address: the ICS file(s) for the rest of
// the year plus the "next three dates per bin" table, merged. The table bridges the
// turn of the year, when the ICS has run out and the next year's ICS does not exist
// yet (PLAN.md §3.4). Two requests per call (three if two ICS buttons are offered).
func (a *Adapter) Fetch(ctx context.Context, addr provider.Address) ([]provider.Pickup, error) {
	form, err := searchForm(addr.Params, addr.Params["ladeort"])
	if err != nil {
		return nil, err
	}
	body, err := a.post(ctx, form)
	if err != nil {
		return nil, err
	}
	page, err := parseResultPage(body)
	if err != nil {
		return nil, err
	}
	var all []provider.Pickup
	// ICS first: its labels have no size suffix ("Restabfall", not "Restabfall 660/1.100 Liter"),
	// and when both sources know a day the first entry wins.
	for i, button := range page.ICalButtons {
		if i >= 2 { // this year and next year at most
			break
		}
		icsForm, _ := searchForm(addr.Params, addr.Params["ladeort"])
		icsForm.Del("anzeigen")
		icsForm.Set("ical", button)
		raw, err := a.post(ctx, icsForm)
		if err != nil {
			return nil, err
		}
		events, err := parseICS(raw, a.berlin)
		if err != nil {
			return nil, err
		}
		all = append(all, events...)
	}
	all = append(all, page.Pickups...)
	merged := mergePickups(all)
	if len(merged) == 0 {
		return nil, ErrNoPickups
	}
	return merged, nil
}

// gemeindeOf takes the municipality from the coverage registry (it comes from the
// postal code, so the user is not asked again) and falls back to the one in the
// address.
func gemeindeOf(area coverage.Area, fallback string) (string, error) {
	if g := strings.TrimSpace(area.ProviderParams["gemeinde"]); g != "" {
		return g, nil
	}
	if g := strings.TrimSpace(fallback); g != "" {
		return g, nil
	}
	return "", errors.New("aha: municipality (provider param \"gemeinde\") is missing")
}

// letterOf returns the page letter A..Z a street is listed under: the first
// letter of its normalized key, so Ä/Ö/Ü go under A/O/U like on the website and
// "St. Johannes-Weg" and "Sankt Johannes-Weg" are both under S.
func letterOf(name string) (string, bool) {
	k := streets.Key(name)
	if k == "" || k[0] < 'a' || k[0] > 'z' {
		return "", false
	}
	return strings.ToUpper(k[:1]), true
}

// searchForm builds the form fields the website's own page sends.
func searchForm(p map[string]string, ladeort string) (url.Values, error) {
	if p["gemeinde"] == "" || p["strasse"] == "" || p["hausnr"] == "" {
		return nil, errors.New("aha: address parameters are incomplete")
	}
	f := url.Values{}
	f.Set("gemeinde", p["gemeinde"])
	f.Set("aktuelle_gemeinde", p["gemeinde"])
	f.Set("von", p["von"])
	f.Set("strasse", p["strasse"])
	f.Set("hausnr", p["hausnr"])
	f.Set("hausnraddon", p["hausnraddon"])
	if ladeort != "" {
		f.Set("ladeort", ladeort) // exact value, trailing space included
	}
	f.Set("anzeigen", "Suchen")
	return f, nil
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

func (a *Adapter) do(ctx context.Context, req *http.Request) ([]byte, error) {
	release, err := a.pace(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept-Language", "de")
	resp, err := a.client.Do(req)
	if err != nil {
		// The error text contains the URL; for GET that is municipality and letter,
		// for POST only the base address. No personal data either way.
		return nil, fmt.Errorf("aha: request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return nil, fmt.Errorf("aha: unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("aha: reading the answer failed: %w", err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("aha: answer too large: %w", ErrUnexpectedPage)
	}
	return body, nil
}

func (a *Adapter) get(ctx context.Context, q url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	return a.do(ctx, req)
}

func (a *Adapter) post(ctx context.Context, form url.Values) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return a.do(ctx, req)
}

// streetsForLetter returns the street list of one municipality and letter, from
// the cache when it is younger than 7 days, otherwise from the website. If the
// website fails and an old copy exists, the old copy is better than an error:
// street names almost never change.
func (a *Adapter) streetsForLetter(ctx context.Context, gemeinde, letter string) ([]street, error) {
	scope := "gemeinde:" + gemeinde + ":" + letter
	var stale []street
	if a.cache != nil {
		data, at, ok, err := a.cache.GetStreetCache(ctx, ProviderID, scope)
		if err == nil && ok {
			var values []string
			if json.Unmarshal([]byte(data), &values) == nil {
				list := streetsFromValues(values)
				if a.now().Sub(time.Unix(at, 0)) < streetCacheTTL {
					return list, nil
				}
				stale = list
			}
		}
	}
	body, err := a.get(ctx, url.Values{"gemeinde": {gemeinde}, "von": {letter}})
	var values []string
	if err == nil {
		values, err = parseStreetPage(body)
	}
	if err != nil {
		if stale != nil {
			return stale, nil
		}
		return nil, err
	}
	if a.cache != nil {
		if data, err := json.Marshal(values); err == nil {
			// A failing cache write must not fail the user's request.
			_ = a.cache.PutStreetCache(ctx, ProviderID, scope, string(data), a.now().Unix())
		}
	}
	return streetsFromValues(values), nil
}

func parseICS(raw []byte, loc *time.Location) ([]provider.Pickup, error) {
	if !bytes.Contains(raw, []byte("BEGIN:VCALENDAR")) {
		return nil, fmt.Errorf("aha: answer is not a calendar: %w", ErrUnexpectedPage)
	}
	events, err := ics.Parse(bytes.NewReader(raw), loc)
	if err != nil {
		return nil, fmt.Errorf("aha: calendar unreadable: %w", err)
	}
	out := make([]provider.Pickup, 0, len(events))
	for _, e := range events {
		label, shifted := splitHolidayMark(e.Summary)
		if label == "" {
			continue
		}
		out = append(out, provider.Pickup{Day: e.Day, Type: classify(label), RawLabel: label, Shifted: shifted})
	}
	return out, nil
}
