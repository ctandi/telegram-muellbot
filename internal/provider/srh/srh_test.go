package srh

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func file(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeSRH serves the recorded files in testdata/ like the real website does. The search
// is emulated from the recorded street lists: prefix match, case-insensitive, nothing below
// 3 characters, at most 10 streets. That is what was observed live (see srh.go).
type fakeSRH struct {
	t       *testing.T
	srv     *httptest.Server
	streets []map[string]any // all known streets, raw JSON objects as SRH sends them

	mu         sync.Mutex
	searches   []string // the prefixes that were searched, in order
	icsQueries []string // the hnIds values that were requested
	times      []time.Time
	userAgents []string
	limits     []string
	// override lets a test replace the answer of any request.
	override func(r *http.Request) (status int, body []byte, ok bool)
}

func newFake(t *testing.T) *fakeSRH {
	f := &fakeSRH{t: t}
	seen := map[float64]bool{}
	for _, name := range []string{"search_rathausmarkt.json", "search_rathaus_lowercase.json", "search_moenckebergstr.json", "synthetic_streets.json"} {
		var list []map[string]any
		if err := json.Unmarshal(file(t, name), &list); err != nil {
			t.Fatal(err)
		}
		for _, s := range list {
			if id := s["id"].(float64); !seen[id] {
				seen[id] = true
				f.streets = append(f.streets, s)
			}
		}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSRH) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.times = append(f.times, time.Now())
	f.userAgents = append(f.userAgents, r.Header.Get("User-Agent"))
	if f.override != nil {
		if status, body, ok := f.override(r); ok {
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
	}
	switch r.URL.Path {
	case "/abfuhrkalender":
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", 405)
			return
		}
		q := r.URL.Query()
		if q.Get("tx_srh_pickups[action]") != "addresses" || q.Get("tx_srh_pickups[controller]") != "PickUps" || q.Get("type") != "10002" {
			http.Error(w, "wrong query", 400)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, "not multipart", 400)
			return
		}
		prefix := r.MultipartForm.Value["tx_srh_pickups[street]"][0]
		f.searches = append(f.searches, prefix)
		f.limits = append(f.limits, r.MultipartForm.Value["tx_srh_pickups[limit]"][0])
		out := []map[string]any{}
		if len([]rune(prefix)) >= 3 {
			for _, s := range f.streets {
				if strings.HasPrefix(strings.ToLower(s["name"].(string)), strings.ToLower(prefix)) && len(out) < 10 {
					out = append(out, s)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	case "/kalender/abholtermine.ics":
		ids := r.URL.Query().Get("hnIds")
		f.icsQueries = append(f.icsQueries, ids)
		name := map[string]string{
			"227997":        "rathausmarkt_5.ics",
			"117368,117271": "moenckebergstr_1_and_3_batch.ics",
			"999999999":     "unknown_hnid.ics",
			"900101":        "synthetic_all_types.ics",
		}[ids]
		if name == "" {
			// A real unknown id also gives an empty calendar.
			name = "unknown_hnid.ics"
		}
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		_, _ = w.Write(file(f.t, name))
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeSRH) adapter(cache provider.StreetCache) *Adapter {
	return New(Options{BaseURL: f.srv.URL + "/abfuhrkalender", ICSURL: f.srv.URL + "/kalender/abholtermine.ics", Cache: cache, MinInterval: -1})
}

func (f *fakeSRH) searchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.searches)
}

func (f *fakeSRH) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.times)
}

type memCache struct {
	mu   sync.Mutex
	data map[string]string
	at   map[string]int64
}

func newMemCache() *memCache { return &memCache{data: map[string]string{}, at: map[string]int64{}} }
func (c *memCache) GetStreetCache(_ context.Context, p, s string) (string, int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d, ok := c.data[p+"|"+s]
	return d, c.at[p+"|"+s], ok, nil
}
func (c *memCache) PutStreetCache(_ context.Context, p, s, d string, at int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[p+"|"+s], c.at[p+"|"+s] = d, at
	return nil
}

var hamburg = coverage.Area{ID: "hamburg", Name: "Hamburg"}

func addr(street, number, suffix string) provider.NormalizedAddress {
	return provider.NormalizedAddress{ZIP: "20095", Municipality: "Hamburg", Street: street, HouseNumber: number, Suffix: suffix}
}

func labels(as []provider.Address) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Label)
	}
	return out
}

// ---- Resolve ----------------------------------------------------------------------------

func TestResolveExact(t *testing.T) {
	f := newFake(t)
	got, err := f.adapter(nil).Resolve(context.Background(), hamburg, addr("Rathausmarkt", "5", ""))
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Address{{
		Provider: "srh",
		Key:      "srh:227997",
		Params:   map[string]string{"hnId": "227997"},
		Label:    "Rathausmarkt 5, Hamburg",
		City:     "Hamburg",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
	if !reflect.DeepEqual(f.searches, []string{"Rathausmarkt"}) {
		t.Errorf("searches %q: the exact spelling must be found with one request", f.searches)
	}
	if f.limits[0] != "10" {
		t.Errorf("limit %q", f.limits[0])
	}
	for _, ua := range f.userAgents {
		if ua != "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)" {
			t.Errorf("wrong User-Agent %q", ua)
		}
	}
}

func TestResolveUmlautAndSuffixLetters(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	got, err := a.Resolve(ctx, hamburg, addr("Mönckebergstraße", "11", ""))
	if err != nil || len(got) != 1 || got[0].Key != "srh:89737" {
		t.Fatalf("Mönckebergstraße 11: %v %v", got, err)
	}
	// Suffixes: "12a" must not be mixed up with "12", upper/lower case and a space in SRH's
	// text ("12 b") do not matter.
	for _, c := range []struct{ num, suffix, label string }{
		{"12", "", "Musterweg 12, Hamburg"},
		{"12", "a", "Musterweg 12a, Hamburg"},
		{"12", "A", "Musterweg 12a, Hamburg"},
		{"12", "b", "Musterweg 12 b, Hamburg"},
		{"012", "", "Musterweg 12, Hamburg"},
	} {
		got, err := a.Resolve(ctx, hamburg, addr("Musterweg", c.num, c.suffix))
		if err != nil || len(got) != 1 || got[0].Label != c.label {
			t.Errorf("%s%s: %v %v, want %q", c.num, c.suffix, labels(got), err, c.label)
		}
	}
}

func TestResolveSpellingVariants(t *testing.T) {
	// The street index may write the name differently from SRH ("Rathausstr." vs "Rathausstraße").
	f := newFake(t)
	a := f.adapter(nil)
	for _, street := range []string{"Rathausstraße", "Rathausstr.", "Rathausstrasse", "RATHAUSSTR", "  Rathausstr  ", "Rathaus-Str.", "Rathaus Str."} {
		got, err := a.Resolve(context.Background(), hamburg, addr(street, "1", ""))
		if err != nil || len(got) != 1 || got[0].Label != "Rathausstraße 1, Hamburg" {
			t.Errorf("%q: got %v, err %v", street, labels(got), err)
		}
	}
	// "Rathaus Str." needs a second try: "Rathaus Str" finds nothing, "Rathausstr" does.
	f.searches = nil
	if got, _ := a.Resolve(context.Background(), hamburg, addr("Rathaus Str.", "1", "")); len(got) != 1 {
		t.Fatal("not found")
	}
	if !reflect.DeepEqual(f.searches, []string{"Rathaus Str", "Rathausstr"}) {
		t.Errorf("tried %q", f.searches)
	}
	// "Pl." in the index is searched with the prefix "pl", which finds SRH's "Platz" as well.
	if v := searchVariants("Opernpl."); !reflect.DeepEqual(v, []string{"Opernpl", "Opern"}) {
		t.Errorf("variants %q", v)
	}
}

func TestSearchVariants(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"Musterstraße", []string{"Musterstraße", "Musterstr", "Muster"}},
		{"Musterstr.", []string{"Musterstr", "Muster"}},
		{"Muster Straße", []string{"Muster Straße", "Muster str", "Musterstr", "Muster"}},
		{"Marktplatz", []string{"Marktplatz", "Marktpl", "Markt"}},
		{"Neuer Wall", []string{"Neuer Wall"}},
		{"Ab", nil},
		{"", nil},
	} {
		if got := searchVariants(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestResolveAmbiguousStreet(t *testing.T) {
	// Hand-written fixture: two streets with the same name, both having a number 7.
	got, err := newFake(t).adapter(nil).Resolve(context.Background(), hamburg, addr("Doppelstraße", "7", ""))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d candidates, want 2", len(got))
	}
	want := []string{"Doppelstraße 7, Hamburg (Variante 1)", "Doppelstraße 7, Hamburg (Variante 2)"}
	if !reflect.DeepEqual(labels(got), want) {
		t.Errorf("labels %q, want %q", labels(got), want)
	}
	if got[0].Key == got[1].Key {
		t.Error("the two candidates must be different addresses")
	}
	// Number 8 exists in one of the two streets only: that is a clear answer.
	got, err = newFake(t).adapter(nil).Resolve(context.Background(), hamburg, addr("Doppelstraße", "8", ""))
	if err != nil || len(got) != 1 || got[0].Key != "srh:900302" {
		t.Fatalf("number 8: %v %v", got, err)
	}
}

func TestResolveHouseNumberMissingListsTheStreet(t *testing.T) {
	// The Rathaus itself, Rathausmarkt 1, is not in SRH's list (checked live).
	got, err := newFake(t).adapter(nil).Resolve(context.Background(), hamburg, addr("Rathausmarkt", "1", ""))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Rathausmarkt 3, Hamburg", "Rathausmarkt 4, Hamburg", "Rathausmarkt 5, Hamburg",
		"Rathausmarkt 7, Hamburg", "Rathausmarkt 19, Hamburg",
		"Rathausmarkt o. Nr., Hamburg", "Rathausmarkt o.Nr., Hamburg", "Rathausmarkt Pavillon 3, Hamburg",
	}
	if !reflect.DeepEqual(labels(got), want) {
		t.Fatalf("labels %q\nwant   %q", labels(got), want)
	}
	for _, c := range got {
		if c.Key == "" || c.Params["hnId"] == "" || c.City != "Hamburg" {
			t.Errorf("candidate not usable: %+v", c)
		}
	}
	// 12a is not listed, but 12 and 12b are: the whole street is offered, numbers sorted.
	got, _ = newFake(t).adapter(nil).Resolve(context.Background(), hamburg, addr("Musterweg", "13", ""))
	want = []string{"Musterweg 1, Hamburg", "Musterweg 12, Hamburg", "Musterweg 12a, Hamburg", "Musterweg 12 b, Hamburg", "Musterweg o. Nr., Hamburg"}
	if !reflect.DeepEqual(labels(got), want) {
		t.Errorf("labels %q\nwant   %q", labels(got), want)
	}
}

func TestResolveStreetWithOnlyOtherNumber(t *testing.T) {
	// One listed number, and it is not the one asked for: the single entry comes back with
	// SRH's number in the label, so the confirm screen shows the difference.
	got, err := newFake(t).adapter(nil).Resolve(context.Background(), hamburg, addr("Stichweg", "6", ""))
	if err != nil || len(got) != 1 || got[0].Label != "Stichweg 5, Hamburg" {
		t.Fatalf("%v %v", labels(got), err)
	}
}

func TestResolveUnknownStreet(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	for _, street := range []string{"Qqqqzzz", "Hauptstraße", "Zabelweg"} {
		got, err := a.Resolve(context.Background(), hamburg, addr(street, "1", ""))
		if err != nil || got != nil {
			t.Errorf("%q: got %v, %v; want no candidates and no error", street, got, err)
		}
	}
	// Streets that cannot be searched at all cost no request.
	before := f.requestCount()
	for _, street := range []string{"", "Ab", "  "} {
		got, err := a.Resolve(context.Background(), hamburg, addr(street, "1", ""))
		if err != nil || got != nil {
			t.Errorf("%q: got %v, %v", street, got, err)
		}
	}
	if f.requestCount() != before {
		t.Error("too short a street must not reach the website")
	}
}

func TestResolveInputProblems(t *testing.T) {
	f := newFake(t)
	if _, err := f.adapter(nil).Resolve(context.Background(), hamburg, addr("Rathausmarkt", "", "")); err == nil {
		t.Error("missing house number must be an error")
	}
	if f.requestCount() != 0 {
		t.Error("no request expected")
	}
}

// ---- NextStep, SearchStreets ------------------------------------------------------------

func TestNextStepIsDoneWithoutNetwork(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	cands, _ := a.Resolve(context.Background(), hamburg, addr("Rathausmarkt", "5", ""))
	before := f.requestCount()
	step, final, err := a.NextStep(context.Background(), hamburg, cands[0], nil)
	if err != nil || step.Kind != provider.StepDone {
		t.Fatal(step, err)
	}
	if !reflect.DeepEqual(final, cands[0]) {
		t.Errorf("final %+v differs from %+v", final, cands[0])
	}
	if f.requestCount() != before {
		t.Error("NextStep must not use the network")
	}
	// A stored address without Key gets it back from the hnId.
	bare := provider.Address{Provider: "srh", Params: map[string]string{"hnId": "42"}}
	_, final, err = a.NextStep(context.Background(), hamburg, bare, nil)
	if err != nil || final.Key != "srh:42" || final.City != "Hamburg" {
		t.Errorf("%+v %v", final, err)
	}
	for _, bad := range []map[string]string{nil, {"hnId": ""}, {"hnId": "12x"}, {"hnId": "1&hnIds=2"}} {
		if _, _, err := a.NextStep(context.Background(), hamburg, provider.Address{Params: bad}, nil); err == nil {
			t.Errorf("params %v must be rejected", bad)
		}
	}
}

func TestSearchStreets(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	got, err := a.SearchStreets(ctx, hamburg, "rath")
	if err != nil || !reflect.DeepEqual(got, []string{"Rathausmarkt", "Rathausstraße"}) {
		t.Fatalf("%q %v", got, err)
	}
	// "Rathausstr." in the user's spelling still finds "Rathausstraße".
	got, err = a.SearchStreets(ctx, hamburg, "Rathausstr.")
	if err != nil || !reflect.DeepEqual(got, []string{"Rathausstraße"}) {
		t.Fatalf("%q %v", got, err)
	}
	// The same name twice (two streets) is listed once.
	got, _ = a.SearchStreets(ctx, hamburg, "Doppel")
	if !reflect.DeepEqual(got, []string{"Doppelstraße"}) {
		t.Errorf("%q", got)
	}
	// Shorter than 3 characters: nothing, and no request.
	before := f.requestCount()
	got, err = a.SearchStreets(ctx, hamburg, "ra")
	if err != nil || got != nil || f.requestCount() != before {
		t.Errorf("short query: %v %v, %d new requests", got, err, f.requestCount()-before)
	}
	got, err = a.SearchStreets(ctx, hamburg, "Qqqqzzz")
	if err != nil || got != nil {
		t.Errorf("unknown prefix: %v %v", got, err)
	}
}

// ---- Fetch ------------------------------------------------------------------------------

func TestFetchRealCalendar(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	cands, _ := a.Resolve(context.Background(), hamburg, addr("Rathausmarkt", "5", ""))
	got, err := a.Fetch(context.Background(), cands[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.icsQueries, []string{"227997"}) {
		t.Errorf("calendar requests %q", f.icsQueries)
	}
	if first := got[0]; first != (provider.Pickup{Day: "2026-12-14", Type: waste.Paper, RawLabel: "Abfuhr blaue Papiertonne"}) {
		t.Errorf("first pickup %+v", got[0])
	}
	if second := got[1]; second != (provider.Pickup{Day: "2026-12-15", Type: waste.Residual, RawLabel: "Abfuhr schwarze Restmülltonne"}) {
		t.Errorf("second pickup %+v", got[1])
	}
	counts := map[waste.Type]int{}
	for i, p := range got {
		counts[p.Type]++
		if p.Shifted {
			t.Errorf("%+v: SRH never marks shifts", p)
		}
		if i > 0 && got[i-1].Day > p.Day {
			t.Errorf("not sorted at %d", i)
		}
		if p.Day < "2026-12-14" || p.Day > "2027-04-13" {
			t.Errorf("date %s outside the recorded range", p.Day)
		}
	}
	// 35 black, 35 blue, 9 yellow, 2 Christmas-tree events in the file (81 in all).
	want := map[waste.Type]int{waste.Residual: 35, waste.Paper: 35, waste.Packaging: 9, waste.ChristmasTree: 2}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("counts %v, want %v", counts, want)
	}
	if len(got) != 81 {
		t.Errorf("%d pickups, want 81", len(got))
	}
}

func TestFetchMapsAllContainerTypes(t *testing.T) {
	f := newFake(t)
	got, err := f.adapter(nil).Fetch(context.Background(), provider.Address{Params: map[string]string{"hnId": "900101"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Pickup{
		{Day: "2026-12-15", Type: waste.Residual, RawLabel: "Abfuhr schwarze Restmülltonne"}, // the duplicate event is merged
		{Day: "2026-12-16", Type: waste.Bio, RawLabel: "Abfuhr grüne Biotonne"},
		{Day: "2026-12-17", Type: waste.Paper, RawLabel: "Abfuhr blaue Papiertonne"},
		{Day: "2026-12-17", Type: waste.Packaging, RawLabel: "Abfuhr gelbe Wertstofftonne/-sack"},
		{Day: "2026-12-18", Type: waste.Leaves, RawLabel: "Abfuhr Laubsäcke"},
		{Day: "2026-12-19", Type: waste.Other, RawLabel: "Abfuhr Sperrmüll"}, // unknown type "bulky": kept as Other
		{Day: "2026-12-20", Type: waste.Bio, RawLabel: "Abfuhr Biotonne"},    // no property: classified by the title
		{Day: "2026-12-21", Type: waste.Other, RawLabel: "Abfuhr Irgendwas Neues"},
		{Day: "2026-12-22", Type: waste.Residual, RawLabel: "Abfuhr schwarze Restmülltonne"}, // folded lines are joined
		{Day: "2027-01-09", Type: waste.ChristmasTree, RawLabel: "Abfuhr Weihnachtsbäume"},
	}
	if !reflect.DeepEqual(got, want) {
		for i := range got {
			t.Logf("got[%d] %+v", i, got[i])
		}
		t.Fatalf("pickups differ, got %d want %d", len(got), len(want))
	}
}

func TestFetchUnknownContainerKeepsRawLabelWhenSummaryIsMissing(t *testing.T) {
	raw := []byte("BEGIN:VCALENDAR\nBEGIN:VEVENT\nDTSTART;VALUE=DATE:20261215\nX-SRH-CONTAINER-TYPE:purple\nEND:VEVENT\nEND:VCALENDAR\n")
	got, err := parseCalendar(raw)
	if err != nil || len(got) != 1 || got[0].Type != waste.Other || got[0].RawLabel != "purple" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestFetchEmptyCalendarIsAnError(t *testing.T) {
	// SRH answers an unknown hnId with HTTP 200 and a calendar without events.
	f := newFake(t)
	_, err := f.adapter(nil).Fetch(context.Background(), provider.Address{Params: map[string]string{"hnId": "999999999"}})
	if !errors.Is(err, ErrNoPickups) {
		t.Fatalf("got %v, want ErrNoPickups", err)
	}
}

func TestFetchProblems(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	ok := provider.Address{Params: map[string]string{"hnId": "227997"}}

	f.override = func(*http.Request) (int, []byte, bool) { return 200, []byte("<html>Wartungsarbeiten</html>"), true }
	if _, err := a.Fetch(ctx, ok); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("html instead of calendar: %v", err)
	}
	f.override = func(*http.Request) (int, []byte, bool) { return 503, []byte("down"), true }
	if _, err := a.Fetch(ctx, ok); err == nil || errors.Is(err, ErrNoPickups) {
		t.Errorf("503: %v", err)
	}
	f.override = func(*http.Request) (int, []byte, bool) { return 429, nil, true }
	if _, err := a.Fetch(ctx, ok); !errors.Is(err, ErrRateLimited) {
		t.Errorf("429: %v", err)
	}
	f.override = func(*http.Request) (int, []byte, bool) {
		return 200, []byte("BEGIN:VCALENDAR\n" + strings.Repeat("X", maxBody) + "END:VCALENDAR"), true
	}
	if _, err := a.Fetch(ctx, ok); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("huge answer: %v", err)
	}
	// A damaged stored address never reaches the website.
	f.override = nil
	before := f.requestCount()
	if _, err := a.Fetch(ctx, provider.Address{Params: map[string]string{"hnId": "1,2"}}); err == nil {
		t.Error("several ids must be refused")
	}
	if f.requestCount() != before {
		t.Error("request sent for a bad hnId")
	}
}

func TestSearchAnswerThatIsNotAJSONList(t *testing.T) {
	f := newFake(t)
	f.override = func(*http.Request) (int, []byte, bool) { return 200, []byte(`{"error":"x"}`), true }
	_, err := f.adapter(nil).Resolve(context.Background(), hamburg, addr("Rathausmarkt", "5", ""))
	if !errors.Is(err, ErrUnexpectedPage) {
		t.Fatalf("got %v", err)
	}
}

// ---- cache, pacing, privacy -------------------------------------------------------------

func TestStreetCache(t *testing.T) {
	f := newFake(t)
	cache := newMemCache()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: f.srv.URL + "/abfuhrkalender", ICSURL: f.srv.URL + "/kalender/abholtermine.ics", Cache: cache, MinInterval: -1, Now: func() time.Time { return now }})
	ctx := context.Background()

	if _, err := a.Resolve(ctx, hamburg, addr("Rathausmarkt", "5", "")); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.data["srh|prefix:rathausmarkt"]; !ok {
		t.Fatalf("search not cached under the expected scope: %v", cache.data)
	}
	// Same street again, in other spelling of case and another house number: from the cache.
	if got, err := a.Resolve(ctx, hamburg, addr("RATHAUSMARKT", "4", "")); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if n := f.searchCount(); n != 1 {
		t.Errorf("second call must come from the cache, but there were %d searches", n)
	}
	// An empty answer is cached too (protects the website from repeated typos).
	_, _ = a.SearchStreets(ctx, hamburg, "Qqqqzzz")
	_, _ = a.SearchStreets(ctx, hamburg, "qqqqzzz")
	if n := f.searchCount(); n != 2 {
		t.Errorf("empty answers must be cached, %d searches", n)
	}

	// After 25 hours the search is repeated ...
	now = now.Add(25 * time.Hour)
	if _, err := a.Resolve(ctx, hamburg, addr("Rathausmarkt", "5", "")); err != nil {
		t.Fatal(err)
	}
	if n := f.searchCount(); n != 3 {
		t.Errorf("expired cache must be refreshed, %d searches", n)
	}
	// ... but if the website is down, the old answer is still used.
	now = now.Add(25 * time.Hour)
	f.override = func(*http.Request) (int, []byte, bool) { return 503, []byte("down"), true }
	got, err := a.Resolve(ctx, hamburg, addr("Rathausmarkt", "5", ""))
	if err != nil || len(got) != 1 {
		t.Errorf("stale cache should save the request: %v %v", got, err)
	}
}

func TestOnlySearchesAreCached(t *testing.T) {
	// Dates must always come from the website (our own database is the cache, PLAN.md §3.5).
	f := newFake(t)
	cache := newMemCache()
	a := f.adapter(cache)
	ok := provider.Address{Params: map[string]string{"hnId": "227997"}}
	for i := 0; i < 2; i++ {
		if _, err := a.Fetch(context.Background(), ok); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.icsQueries) != 2 || len(cache.data) != 0 {
		t.Errorf("%d calendar requests, cache %v", len(f.icsQueries), cache.data)
	}
}

func TestRequestsAreSpaced(t *testing.T) {
	f := newFake(t)
	const gap = 120 * time.Millisecond
	a := New(Options{BaseURL: f.srv.URL + "/abfuhrkalender", ICSURL: f.srv.URL + "/kalender/abholtermine.ics", MinInterval: gap})
	ctx := context.Background()
	var wg sync.WaitGroup
	// Three callers at the same moment must still produce spaced requests.
	for _, q := range []string{"rathausm", "rathauss", "moenckeb"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = a.SearchStreets(ctx, hamburg, q)
		}()
	}
	wg.Wait()
	_, _ = a.Fetch(ctx, provider.Address{Params: map[string]string{"hnId": "227997"}})
	if len(f.times) != 4 {
		t.Fatalf("%d requests", len(f.times))
	}
	for i := 1; i < len(f.times); i++ {
		if d := f.times[i].Sub(f.times[i-1]); d < gap-20*time.Millisecond {
			t.Errorf("requests %d and %d only %v apart, want at least %v", i-1, i, d, gap)
		}
	}
}

func TestDefaultIntervalIsOneSecond(t *testing.T) {
	if a := New(Options{}); a.minGap != time.Second {
		t.Errorf("default gap %v", a.minGap)
	}
	if a := New(Options{}); a.baseURL != DefaultSearchURL || a.icsURL != DefaultICSURL {
		t.Error("default URLs")
	}
}

func TestErrorsDoNotContainTheAddress(t *testing.T) {
	// A closed server makes Go's own error text contain the URL, with the hnId in it.
	f := newFake(t)
	a := f.adapter(nil)
	f.srv.Close()
	_, err := a.Fetch(context.Background(), provider.Address{Params: map[string]string{"hnId": "227997"}})
	if err == nil || strings.Contains(err.Error(), "227997") || strings.Contains(err.Error(), "hnIds") {
		t.Errorf("error leaks the address: %v", err)
	}
	_, err = a.Resolve(context.Background(), hamburg, addr("Geheimweg", "5", ""))
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "geheimweg") {
		t.Errorf("error leaks the street: %v", err)
	}
}

func TestSourceHasNoLogging(t *testing.T) {
	// The adapter must never log addresses, street names or typed text. The simplest
	// guarantee is that it does not log at all (the callers log what is safe).
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"log.", "slog.", "fmt.Print", "fmt.Fprint(os.Std", "println("} {
			if strings.Contains(string(src), bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
}

func TestBatchFixtureCannotBeSplitByHnID(t *testing.T) {
	// Documents the finding from the live check (see the package comment): the combined
	// calendar of two hnIds holds the events of both, but nothing in an event names its hnId.
	raw := file(t, "moenckebergstr_1_and_3_batch.ics")
	got, err := parseCalendar(raw)
	if err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	s := string(raw)
	if !strings.Contains(s, "LOCATION:Mönckebergstraße 1") || !strings.Contains(s, "LOCATION:Mönckebergstraße 3") {
		t.Error("expected the LOCATION texts of both addresses")
	}
	for _, id := range []string{"117368", "117271"} {
		// The ids only appear in the calendar's own SOURCE line, never inside an event.
		if n := strings.Count(s, id); n != 1 {
			t.Errorf("hnId %s appears %d times, want only in SOURCE", id, n)
		}
	}
}
