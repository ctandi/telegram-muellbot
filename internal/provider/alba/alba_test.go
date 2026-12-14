package alba

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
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

// request is what the fake server saw: the parameters without ALBA's long
// "tx_mfabfallkalender_mfabfallkalender[...]" wrapper.
type request struct {
	params map[string]string
	raw    string
	at     time.Time
	ua     string
}

// fakeAlba serves the recorded files in testdata/ like the real website does.
type fakeAlba struct {
	t   *testing.T
	srv *httptest.Server

	mu   sync.Mutex
	reqs []request

	// searches maps a lower-cased search text to a fixture file; every other text
	// gets the recorded "no result" page, like the real site.
	searches map[string]string
	// houses maps ALBA's street spelling to a house-number fixture.
	houses map[string]string
	// calendars maps "<street>|<hausnr>|<zusatz>|<year>" to an ICS; a missing entry
	// is a valid but empty calendar.
	calendars map[string][]byte
	// override lets a test replace the answer of one request.
	override func(r request) (status int, body []byte, ok bool)
}

func newFake(t *testing.T) *fakeAlba {
	f := &fakeAlba{
		t: t,
		searches: map[string]string{
			"altstadtmarkt": "ajaxlist_altstadtmarkt.html",
			"alt":           "synthetic_ajaxlist_alt.html",
			"hauptstraße":   "synthetic_ajaxlist_hauptstrasse.html",
			"haupt":         "synthetic_ajaxlist_hauptstrasse.html",
			"bahnhofstr.":   "synthetic_ajaxlist_ambiguous.html",
		},
		houses: map[string]string{
			"Altstadtmarkt": "hnrlist_altstadtmarkt.html",
			"Hauptstraße":   "synthetic_hnrlist_hauptstrasse.html",
			"Bahnhofstr.":   "synthetic_hnrlist_bahnhofstr.html",
			"Bahnhofstraße": "synthetic_hnrlist_bahnhofstrasse.html",
		},
		calendars: map[string][]byte{
			"Altstadtmarkt|7||2026": file(t, "altstadtmarkt_7_2026.ics"),
			"Altstadtmarkt|7||2027": file(t, "altstadtmarkt_7_2027.ics"),
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func file(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const emptyCalendar = "BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:https://alba-bs.de\nEND:VCALENDAR\n"

func (f *fakeAlba) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	req := request{params: map[string]string{}, raw: r.URL.RawQuery, at: time.Now(), ua: r.Header.Get("User-Agent")}
	for k, v := range r.URL.Query() {
		req.params[strings.TrimSuffix(strings.TrimPrefix(k, paramPrefix+"["), "]")] = v[0]
	}
	f.reqs = append(f.reqs, req)
	if f.override != nil {
		if status, body, ok := f.override(req); ok {
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
	}
	switch req.params["action"] {
	case "ajaxlist":
		name, ok := f.searches[strings.ToLower(req.params["mf-trash-search"])]
		if !ok {
			name = "ajaxlist_noresult.html"
		}
		_, _ = w.Write(file(f.t, name))
	case "hnrlist":
		name, ok := f.houses[req.params["mf-trash-strasse"]]
		if !ok {
			name = "ajaxlist_noresult.html"
		}
		_, _ = w.Write(file(f.t, name))
	case "makeical":
		key := strings.Join([]string{req.params["mf-trash-strasse"], req.params["mf-trash-hausnr"], req.params["mf-trash-hausnrzusatz"], req.params["mf-trash-thisyear"]}, "|")
		w.Header().Set("Content-Type", "text/calendar; charset=utf-8")
		body, ok := f.calendars[key]
		if !ok {
			body = []byte(emptyCalendar)
		}
		_, _ = w.Write(body)
	default:
		http.Error(w, "unknown action in fake", 500)
	}
}

func (f *fakeAlba) adapter(cache provider.StreetCache) *Adapter {
	return New(Options{BaseURL: f.srv.URL, Cache: cache, MinInterval: -1})
}

func (f *fakeAlba) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		out = append(out, r.params["action"])
	}
	return out
}

func (f *fakeAlba) years() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reqs {
		if r.params["action"] == "makeical" {
			out = append(out, r.params["mf-trash-thisyear"])
		}
	}
	return out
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

var braunschweig = coverage.Area{ID: "braunschweig", Name: "Braunschweig"}

func norm(street, nr, suffix string) provider.NormalizedAddress {
	return provider.NormalizedAddress{ZIP: "38100", Municipality: "Braunschweig", Street: street, HouseNumber: nr, Suffix: suffix}
}

func keysOf(list []provider.Address) []string {
	var out []string
	for _, a := range list {
		out = append(out, a.Key)
	}
	return out
}

func labelsOf(list []provider.Address) []string {
	var out []string
	for _, a := range list {
		out = append(out, a.Label)
	}
	return out
}

func TestResolveExact(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	got, err := a.Resolve(context.Background(), braunschweig, norm("Altstadtmarkt", "7", ""))
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Address{{
		Provider: "alba_bs",
		Key:      "alba_bs:altstadtmarkt|7",
		Params:   map[string]string{"strasse": "Altstadtmarkt", "hausnr": "7", "hausnrzusatz": ""},
		Label:    "Altstadtmarkt 7, Braunschweig",
		City:     "Braunschweig",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
	// One search with the confirmed street, one house-number list. Nothing else.
	if acts := f.actions(); !reflect.DeepEqual(acts, []string{"ajaxlist", "hnrlist"}) {
		t.Errorf("requests: %v", acts)
	}
	for _, r := range f.reqs {
		if r.ua != "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)" {
			t.Errorf("wrong User-Agent %q", r.ua)
		}
		if strings.Contains(r.raw, "cHash") {
			t.Errorf("no cHash must be sent: %s", r.raw)
		}
		if r.params["controller"] != "Abfallkalender" {
			t.Errorf("controller missing: %v", r.params)
		}
	}
	if q := f.reqs[0].params["mf-trash-search"]; q != "Altstadtmarkt" {
		t.Errorf("searched for %q", q)
	}
	if s := f.reqs[1].params["mf-trash-strasse"]; s != "Altstadtmarkt" {
		t.Errorf("house numbers asked for %q", s)
	}
}

func TestResolveSpellingVariants(t *testing.T) {
	// OpenStreetMap writes "Hauptstr.", ALBA "Hauptstraße" (here a hand-made fixture).
	for _, in := range []string{"Hauptstr.", "Hauptstrasse", "Hauptstraße", "HAUPTSTR.", "  Hauptstraße "} {
		f := newFake(t)
		a := f.adapter(nil)
		got, err := a.Resolve(context.Background(), braunschweig, norm(in, "12", ""))
		if err != nil || len(got) != 1 {
			t.Errorf("%q: %d candidates, err %v", in, len(got), err)
			continue
		}
		if got[0].Key != "alba_bs:hauptstraße|12" || got[0].Params["strasse"] != "Hauptstraße" {
			t.Errorf("%q: %+v", in, got[0])
		}
	}
	// "Hauptstr." needs exactly two searches (the street as given, then "Hauptstraße"), then the list.
	f := newFake(t)
	if _, err := f.adapter(nil).Resolve(context.Background(), braunschweig, norm("Hauptstr.", "12", "")); err != nil {
		t.Fatal(err)
	}
	if acts := f.actions(); !reflect.DeepEqual(acts, []string{"ajaxlist", "ajaxlist", "hnrlist"}) {
		t.Errorf("requests: %v", acts)
	}
	if q := f.reqs[1].params["mf-trash-search"]; q != "Hauptstraße" {
		t.Errorf("second search was %q", q)
	}
}

func TestResolveSuffix(t *testing.T) {
	a := newFake(t).adapter(nil)
	for _, suffix := range []string{"a", "A", " a "} {
		got, err := a.Resolve(context.Background(), braunschweig, norm("Hauptstr.", "12", suffix))
		if err != nil || len(got) != 1 {
			t.Fatalf("%q: %d %v", suffix, len(got), err)
		}
		if got[0].Key != "alba_bs:hauptstraße|12a" || got[0].Params["hausnrzusatz"] != "a" || got[0].Label != "Hauptstraße 12a, Braunschweig" {
			t.Errorf("%q: %+v", suffix, got[0])
		}
	}
	// "12" without suffix is a different house than "12a".
	got, _ := a.Resolve(context.Background(), braunschweig, norm("Hauptstr.", "12", ""))
	if len(got) != 1 || got[0].Key != "alba_bs:hauptstraße|12" {
		t.Errorf("plain 12: %+v", got)
	}
}

func TestResolveSeveralStreetsMatch(t *testing.T) {
	// ALBA lists "Bahnhofstr." and "Bahnhofstraße" as two streets (hand-made fixture).
	a := newFake(t).adapter(nil)
	ctx := context.Background()

	got, err := a.Resolve(ctx, braunschweig, norm("Bahnhofstr.", "5", ""))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"alba_bs:bahnhofstr.|5", "alba_bs:bahnhofstraße|5"}; !reflect.DeepEqual(keysOf(got), want) {
		t.Errorf("number in both streets: %v", keysOf(got))
	}

	// The number exists in one street only: that one is the answer.
	got, _ = a.Resolve(ctx, braunschweig, norm("Bahnhofstr.", "7", ""))
	if len(got) != 1 || got[0].Key != "alba_bs:bahnhofstr.|7" {
		t.Errorf("number in one street: %v", keysOf(got))
	}

	// In neither: all numbers of both streets, so the user can pick.
	got, _ = a.Resolve(ctx, braunschweig, norm("Bahnhofstr.", "9", ""))
	if want := []string{"Bahnhofstr. 5", "Bahnhofstr. 7", "Bahnhofstraße 5"}; !reflect.DeepEqual(labelsOf(got), want) {
		t.Errorf("labels: %v", labelsOf(got))
	}
}

func TestResolveHouseNumberMissing(t *testing.T) {
	a := newFake(t).adapter(nil)
	ctx := context.Background()
	wantAlt := []string{
		"Altstadtmarkt 1", "Altstadtmarkt 7", "Altstadtmarkt 8", "Altstadtmarkt 10",
		"Altstadtmarkt 11", "Altstadtmarkt 12", "Altstadtmarkt 13",
	}
	for name, n := range map[string]provider.NormalizedAddress{
		"number not in list": norm("Altstadtmarkt", "99", ""),
		"suffix not in list": norm("Altstadtmarkt", "7", "a"),
		"no number given":    norm("Altstadtmarkt", "", ""),
	} {
		got, err := a.Resolve(ctx, braunschweig, n)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(labelsOf(got), wantAlt) {
			t.Errorf("%s: labels %v", name, labelsOf(got))
		}
		for _, c := range got {
			if c.Key == "" || c.Params["hausnr"] == "" || c.Provider != "alba_bs" || c.City != "Braunschweig" {
				t.Errorf("%s: candidate not complete: %+v", name, c)
			}
		}
	}
	// With suffixes: the label shows them ("Hauptstraße 12a").
	got, _ := a.Resolve(ctx, braunschweig, norm("Hauptstraße", "12", "c"))
	if want := []string{"Hauptstraße 12", "Hauptstraße 12a", "Hauptstraße 12b", "Hauptstraße 14"}; !reflect.DeepEqual(labelsOf(got), want) {
		t.Errorf("labels: %v", labelsOf(got))
	}
	// A candidate picked by the user goes through NextStep and gets the final label.
	pick := got[1]
	_, final, err := a.NextStep(ctx, braunschweig, pick, nil)
	if err != nil || final.Key != "alba_bs:hauptstraße|12a" || final.Label != "Hauptstraße 12a, Braunschweig" {
		t.Errorf("picked candidate: %+v %v", final, err)
	}
}

func TestResolveUnknownStreet(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	got, err := a.Resolve(context.Background(), braunschweig, norm("Xyzqwvstraße", "1", ""))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, err %v", got, err)
	}
	acts := f.actions()
	if len(acts) < 2 || len(acts) > 5 {
		t.Errorf("an unknown street should be tried with a few variants (2 to 5), was %d", len(acts))
	}
	for _, act := range acts {
		if act != "ajaxlist" {
			t.Errorf("no house-number request expected, got %v", acts)
		}
	}
}

func TestResolveFindsStreetOnlyViaItsFirstLetters(t *testing.T) {
	// ALBA spells it in a way none of the first variants reaches; the 3-letter net finds it.
	f := newFake(t)
	f.searches["alt"] = "ajaxlist_altstadtmarkt.html"
	a := f.adapter(nil)
	got, err := a.Resolve(context.Background(), braunschweig, norm("Altstadt-Markt", "7", ""))
	if err != nil || len(got) != 1 || got[0].Key != "alba_bs:altstadtmarkt|7" {
		t.Fatalf("got %v, err %v", got, err)
	}
}

func TestResolveInputProblems(t *testing.T) {
	a := newFake(t).adapter(nil)
	if _, err := a.Resolve(context.Background(), braunschweig, norm("  ", "1", "")); err == nil {
		t.Error("empty street must be an error")
	}
}

func TestNextStepDone(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	cands, err := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", ""))
	if err != nil || len(cands) != 1 {
		t.Fatal(cands, err)
	}
	before := len(f.actions())
	step, addr, err := a.NextStep(ctx, braunschweig, cands[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if step.Kind != provider.StepDone || !reflect.DeepEqual(addr, cands[0]) {
		t.Errorf("step %+v, address %+v", step, addr)
	}
	if len(f.actions()) != before {
		t.Error("NextStep must not need the network when the address is complete")
	}
	// An address that cannot be fetched is rejected early.
	if _, _, err := a.NextStep(ctx, braunschweig, provider.Address{Provider: "alba_bs"}, nil); err == nil {
		t.Error("address without street must be an error")
	}
}

func TestNextStepAsksForMissingHouseNumber(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	partial := provider.Address{Provider: "alba_bs", Params: map[string]string{"strasse": "Hauptstraße"}}
	step, _, err := a.NextStep(ctx, braunschweig, partial, nil)
	if err != nil {
		t.Fatal(err)
	}
	if step.Kind != provider.StepChoice || step.ID != "hausnr" || len(step.Options) != 4 {
		t.Fatalf("step %+v", step)
	}
	if step.Options[1].Label != "Hauptstraße 12a" {
		t.Errorf("option label %q", step.Options[1].Label)
	}
	n := len(f.actions())
	step, final, err := a.NextStep(ctx, braunschweig, partial, []provider.Answer{{StepID: "hausnr", OptionID: step.Options[1].ID}})
	if err != nil || step.Kind != provider.StepDone {
		t.Fatalf("step %+v err %v", step, err)
	}
	if final.Key != "alba_bs:hauptstraße|12a" || final.Params["hausnrzusatz"] != "a" {
		t.Errorf("final %+v", final)
	}
	if len(f.actions()) != n {
		t.Error("the answer must not cost a request")
	}
}

func TestSearchStreets(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	got, err := a.SearchStreets(ctx, braunschweig, "Alt")
	if err != nil || !reflect.DeepEqual(got, []string{"Altewiekring", "Altstadtmarkt", "Altstädter Markt"}) {
		t.Errorf("got %v %v", got, err)
	}
	got, err = a.SearchStreets(ctx, braunschweig, "Xyzqwv")
	if err != nil || len(got) != 0 {
		t.Errorf("no result: %v %v", got, err)
	}
	n := len(f.actions())
	// ALBA needs 3 characters: shorter input costs no request and gives no answer.
	for _, q := range []string{"", "  ", "Al", "a.b"} {
		if got, err := a.SearchStreets(ctx, braunschweig, q); err != nil || got != nil {
			t.Errorf("%q: %v %v", q, got, err)
		}
	}
	if len(f.actions()) != n {
		t.Error("short queries must not reach ALBA")
	}
	if f.reqs[0].params["mf-trash-search"] != "Alt" {
		t.Errorf("prefix not sent as typed: %v", f.reqs[0].params)
	}
}

func TestFetchMapsLabelsAndDeduplicates(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
	addr := provider.Address{Provider: "alba_bs", Params: map[string]string{"strasse": "Altstadtmarkt", "hausnr": "7", "hausnrzusatz": ""}}
	got, err := a.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.years(), []string{"2026"}) {
		t.Errorf("years requested in June: %v", f.years())
	}
	// 143 events in the file, two residual-waste bins give every residual date twice.
	counts := map[waste.Type]int{}
	seen := map[string]bool{}
	for i, p := range got {
		counts[p.Type]++
		k := p.Day + "/" + p.Type.Key()
		if seen[k] {
			t.Errorf("duplicate %s", k)
		}
		seen[k] = true
		if !strings.HasPrefix(p.Day, "2026-") {
			t.Errorf("date %s outside 2026", p.Day)
		}
		if i > 0 && got[i-1].Day > p.Day {
			t.Errorf("not sorted at %d", i)
		}
	}
	if len(got) != 91 || counts[waste.Residual] != 52 || counts[waste.Paper] != 13 || counts[waste.Packaging] != 26 {
		t.Errorf("total %d, per type %v", len(got), counts)
	}
	first := got[0]
	if first.Day != "2026-01-06" || first.Type != waste.Residual || first.RawLabel != "Restmüll Abholung" || got[1].Type != waste.Packaging {
		t.Errorf("first pickup %+v", first)
	}
	// The request names the street, number and year like ALBA's own links.
	r := f.reqs[0].params
	if r["action"] != "makeical" || r["mf-trash-strasse"] != "Altstadtmarkt" || r["mf-trash-hausnr"] != "7" || r["mf-trash-thisyear"] != "2026" {
		t.Errorf("request %v", r)
	}
	if _, ok := r["mf-trash-hausnrzusatz"]; !ok {
		t.Error("the suffix parameter must be sent, even when empty")
	}
}

// calendar builds an ICS the way ALBA does (LF line ends, no UID, DTEND == DTSTART).
func calendar(events ...[2]string) []byte {
	var b bytes.Buffer
	b.WriteString("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:https://alba-bs.de\n")
	for _, e := range events {
		fmt.Fprintf(&b, "BEGIN:VEVENT\nLOCATION:Testweg 1\nSUMMARY:%s\nCLASS:PUBLIC\nDTSTART;VALUE=DATE:%s\nDTEND;VALUE=DATE:%s\nDTSTAMP:20261214T000000\nEND:VEVENT\n", e[0], e[1], e[1])
	}
	b.WriteString("END:VCALENDAR\n")
	return b.Bytes()
}

func TestFetchAllFourLabelsAndUnknown(t *testing.T) {
	f := newFake(t)
	f.calendars["Testweg|1||2026"] = calendar(
		[2]string{"Restmüll Abholung", "20260202"},
		[2]string{"Restmüll Abholung", "20260202"}, // second container
		[2]string{"Biotonne Abholung", "20260203"},
		[2]string{"Altpapier Abholung", "20260204"},
		[2]string{"LVP Abholung", "20260205"},
		[2]string{"Sperrmüll Abholung", "20260206"}, // a label we have never seen
		[2]string{"Sperrmüll Abholung", "20260206"},
		[2]string{"Schadstoffmobil", "20260206"}, // other unknown label, same day: both stay
	)
	now := time.Date(2026, 1, 20, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
	got, err := a.Fetch(context.Background(), provider.Address{Params: map[string]string{"strasse": "Testweg", "hausnr": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Pickup{
		{Day: "2026-02-02", Type: waste.Residual, RawLabel: "Restmüll Abholung"},
		{Day: "2026-02-03", Type: waste.Bio, RawLabel: "Biotonne Abholung"},
		{Day: "2026-02-04", Type: waste.Paper, RawLabel: "Altpapier Abholung"},
		{Day: "2026-02-05", Type: waste.Packaging, RawLabel: "LVP Abholung"},
		{Day: "2026-02-06", Type: waste.Other, RawLabel: "Sperrmüll Abholung"},
		{Day: "2026-02-06", Type: waste.Other, RawLabel: "Schadstoffmobil"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestFetchYearEnd(t *testing.T) {
	addr := provider.Address{Params: map[string]string{"strasse": "Altstadtmarkt", "hausnr": "7", "hausnrzusatz": ""}}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	cases := []struct {
		name string
		now  time.Time
		want []string
	}{
		{"November: only this year", time.Date(2026, 11, 30, 12, 0, 0, 0, berlin), []string{"2026"}},
		{"December: this and next year", time.Date(2026, 12, 14, 12, 0, 0, 0, berlin), []string{"2026", "2027"}},
		{"1 December", time.Date(2026, 12, 1, 0, 0, 0, 0, berlin), []string{"2026", "2027"}},
		{"3 January: new year and the old one", time.Date(2027, 1, 3, 12, 0, 0, 0, berlin), []string{"2027", "2026"}},
		{"7 January", time.Date(2027, 1, 7, 12, 0, 0, 0, berlin), []string{"2027", "2026"}},
		{"8 January: only this year", time.Date(2027, 1, 8, 12, 0, 0, 0, berlin), []string{"2027"}},
		// 00:30 on 1 January in Braunschweig is still 31 December 23:30 UTC. The year follows Braunschweig.
		{"midnight in UTC", time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC), []string{"2027", "2026"}},
	}
	for _, c := range cases {
		f := newFake(t)
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return c.now }})
		if _, err := a.Fetch(context.Background(), addr); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(f.years(), c.want) {
			t.Errorf("%s: requested years %v, want %v", c.name, f.years(), c.want)
		}
	}

	// In December the result holds both years, sorted.
	f := newFake(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, berlin)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
	got, err := a.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	last := got[len(got)-1].Day
	if got[0].Day != "2026-01-06" || !strings.HasPrefix(last, "2027-") {
		t.Errorf("range %s .. %s", got[0].Day, last)
	}
	if len(got) != 182 { // 91 days/types per year, none shared between the two years
		t.Errorf("%d pickups", len(got))
	}
}

func TestFetchYearEndNextYearIsOptional(t *testing.T) {
	addr := provider.Address{Params: map[string]string{"strasse": "Altstadtmarkt", "hausnr": "7"}}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, berlin)

	t.Run("next year not published yet", func(t *testing.T) {
		f := newFake(t)
		delete(f.calendars, "Altstadtmarkt|7||2027") // the fake then answers with an empty calendar
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
		got, err := a.Fetch(context.Background(), addr)
		if err != nil || len(got) != 91 {
			t.Fatalf("%d pickups, err %v", len(got), err)
		}
	})
	t.Run("next year fails", func(t *testing.T) {
		f := newFake(t)
		f.override = func(r request) (int, []byte, bool) {
			if r.params["mf-trash-thisyear"] == "2027" {
				return 500, []byte("boom"), true
			}
			return 0, nil, false
		}
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
		got, err := a.Fetch(context.Background(), addr)
		if err != nil || len(got) != 91 {
			t.Fatalf("%d pickups, err %v", len(got), err)
		}
	})
	t.Run("next year is not a calendar", func(t *testing.T) {
		f := newFake(t)
		f.override = func(r request) (int, []byte, bool) {
			if r.params["mf-trash-thisyear"] == "2027" {
				return 200, []byte("<html>Fehler</html>"), true
			}
			return 0, nil, false
		}
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
		if got, err := a.Fetch(context.Background(), addr); err != nil || len(got) != 91 {
			t.Fatalf("%d pickups, err %v", len(got), err)
		}
	})
	t.Run("empty current year is an error even if next year has events", func(t *testing.T) {
		f := newFake(t)
		delete(f.calendars, "Altstadtmarkt|7||2026")
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
		if _, err := a.Fetch(context.Background(), addr); !errors.Is(err, ErrNoPickups) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("cancelled context is not swallowed", func(t *testing.T) {
		f := newFake(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.override = func(r request) (int, []byte, bool) {
			if r.params["mf-trash-thisyear"] == "2027" {
				cancel()
				time.Sleep(200 * time.Millisecond) // the client gives up while we "think"
			}
			return 0, nil, false
		}
		a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return now }})
		if _, err := a.Fetch(ctx, addr); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestFetchErrors(t *testing.T) {
	f := newFake(t)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC) }})
	ctx := context.Background()
	good := provider.Address{Params: map[string]string{"strasse": "Altstadtmarkt", "hausnr": "7"}}

	// An address ALBA does not know gets an empty calendar: that is an error, not "no pickups".
	unknown := provider.Address{Params: map[string]string{"strasse": "Nirgendwo", "hausnr": "1"}}
	if _, err := a.Fetch(ctx, unknown); !errors.Is(err, ErrNoPickups) {
		t.Errorf("empty calendar: %v", err)
	}
	for _, p := range []map[string]string{nil, {"strasse": "x"}, {"hausnr": "1"}} {
		if _, err := a.Fetch(ctx, provider.Address{Params: p}); err == nil {
			t.Errorf("incomplete params %v must be an error", p)
		}
	}
	f.override = func(request) (int, []byte, bool) { return 200, []byte("<html>Wartungsarbeiten</html>"), true }
	if _, err := a.Fetch(ctx, good); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("HTML instead of ICS: %v", err)
	}
	f.override = func(request) (int, []byte, bool) { return 503, []byte("down"), true }
	if _, err := a.Fetch(ctx, good); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("HTTP 503: %v", err)
	}
}

func TestLayoutChangeIsLoud(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	pages := map[string]string{
		"no calendar box":             "<html><body>Fehler</body></html>",
		"box without links or notice": `<html><body><div class="tx-mf-abfallkalender"><div>Irgendwas Neues</div></div></body></html>`,
	}
	for name, page := range pages {
		f.override = func(request) (int, []byte, bool) { return 200, []byte(page), true }
		if _, err := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", "")); !errors.Is(err, ErrUnexpectedPage) {
			t.Errorf("%s, Resolve: %v", name, err)
		}
		if _, err := a.SearchStreets(ctx, braunschweig, "Alt"); !errors.Is(err, ErrUnexpectedPage) {
			t.Errorf("%s, SearchStreets: %v", name, err)
		}
	}
	// A street list that works, but a house-number page that changed.
	f.override = func(r request) (int, []byte, bool) {
		if r.params["action"] == "hnrlist" {
			return 200, []byte(pages["box without links or notice"]), true
		}
		return 0, nil, false
	}
	if _, err := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", "")); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("hnrlist changed: %v", err)
	}
}

func TestHTTPErrorsContainNoAddress(t *testing.T) {
	f := newFake(t)
	f.override = func(request) (int, []byte, bool) { return 500, []byte("boom"), true }
	a := f.adapter(nil)
	_, err := a.Resolve(context.Background(), braunschweig, norm("Altstadtmarkt", "7", ""))
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "Altstadtmarkt") {
		t.Error("errors must not contain the street")
	}

	// A refused connection: net/http would put the whole URL into the error text.
	f.srv.Close()
	_, err = a.Resolve(context.Background(), braunschweig, norm("Altstadtmarkt", "7", ""))
	if err == nil {
		t.Fatal("expected an error")
	}
	for _, s := range []string{"Altstadtmarkt", "mf-trash", "http://"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error leaks %q: %v", s, err)
		}
	}
}

func TestNothingIsLogged(t *testing.T) {
	var buf bytes.Buffer
	oldSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	log.SetOutput(&buf)
	defer func() { slog.SetDefault(oldSlog); log.SetOutput(os.Stderr) }()

	f := newFake(t)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: -1, Now: func() time.Time { return time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC) }})
	ctx := context.Background()
	cands, _ := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", ""))
	_, _ = a.Resolve(ctx, braunschweig, norm("Xyzqwvweg", "1", ""))
	_, _ = a.SearchStreets(ctx, braunschweig, "Alt")
	_, addr, _ := a.NextStep(ctx, braunschweig, cands[0], nil)
	_, _ = a.Fetch(ctx, addr)
	f.override = func(request) (int, []byte, bool) { return 500, nil, true }
	_, _ = a.Fetch(ctx, addr)
	_, _ = a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", ""))
	if buf.Len() != 0 {
		t.Errorf("the adapter must not log, but wrote: %s", buf.String())
	}
}

func TestSearchCache(t *testing.T) {
	f := newFake(t)
	cache := newMemCache()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: f.srv.URL, Cache: cache, MinInterval: -1, Now: func() time.Time { return now }})
	ctx := context.Background()
	count := func(action string) int {
		n := 0
		for _, x := range f.actions() {
			if x == action {
				n++
			}
		}
		return n
	}

	if _, err := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", "")); err != nil {
		t.Fatal(err)
	}
	if len(cache.data) != 1 {
		t.Fatalf("expected one cached search, got %v", cache.data)
	}
	// What is typed or confirmed must not be readable in the database: only a hash is the key.
	for k, v := range cache.data {
		if !strings.HasPrefix(k, "alba_bs|search:") || strings.Contains(strings.ToLower(k), "altstadt") {
			t.Errorf("cache key %q reveals the search text", k)
		}
		if !strings.Contains(v, "Altstadtmarkt") {
			t.Errorf("cached value %q", v)
		}
	}
	if _, err := a.Resolve(ctx, braunschweig, norm("Altstadtmarkt", "7", "")); err != nil {
		t.Fatal(err)
	}
	if count("ajaxlist") != 1 {
		t.Errorf("second search must come from the cache, ajaxlist requests: %d", count("ajaxlist"))
	}

	// After 25 hours the answer is fetched again ...
	now = now.Add(25 * time.Hour)
	if _, err := a.SearchStreets(ctx, braunschweig, "Altstadtmarkt"); err != nil {
		t.Fatal(err)
	}
	if count("ajaxlist") != 2 {
		t.Errorf("expired entry must be refreshed, ajaxlist requests: %d", count("ajaxlist"))
	}
	// ... and an empty answer ("no such street") is cached as well.
	for i := 0; i < 2; i++ {
		if got, err := a.SearchStreets(ctx, braunschweig, "Xyzqwv"); err != nil || len(got) != 0 {
			t.Fatal(got, err)
		}
	}
	if count("ajaxlist") != 3 {
		t.Errorf("negative result must be cached, ajaxlist requests: %d", count("ajaxlist"))
	}

	// ... but if ALBA is down, the old answer is better than an error.
	now = now.Add(48 * time.Hour)
	f.override = func(request) (int, []byte, bool) { return 503, []byte("down"), true }
	got, err := a.SearchStreets(ctx, braunschweig, "Altstadtmarkt")
	if err != nil || !reflect.DeepEqual(got, []string{"Altstadtmarkt"}) {
		t.Errorf("stale cache should save the request: %v %v", got, err)
	}
}

func TestRateLimit(t *testing.T) {
	f := newFake(t)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: 120 * time.Millisecond})
	ctx := context.Background()
	var wg sync.WaitGroup
	// Even from several goroutines at once, requests are spaced out.
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = a.SearchStreets(ctx, braunschweig, fmt.Sprintf("Alt%d", i))
		}(i)
	}
	wg.Wait()
	if len(f.reqs) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(f.reqs))
	}
	for i := 1; i < len(f.reqs); i++ {
		if gap := f.reqs[i].at.Sub(f.reqs[i-1].at); gap < 100*time.Millisecond {
			t.Errorf("requests %d and %d only %v apart", i-1, i, gap)
		}
	}
}

func TestDefaultSpacingIsOneSecond(t *testing.T) {
	if a := New(Options{}); a.minGap != time.Second {
		t.Errorf("default MinInterval is %v", a.minGap)
	}
	if a := New(Options{}); a.baseURL != DefaultURL {
		t.Errorf("default URL %q", a.baseURL)
	}
}

func TestRateLimitRespectsContext(t *testing.T) {
	f := newFake(t)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: time.Hour})
	if _, err := a.SearchStreets(context.Background(), braunschweig, "Alt"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := a.SearchStreets(ctx, braunschweig, "Alt"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a deadline error instead of waiting an hour", err)
	}
}

func TestIDAndDisplayName(t *testing.T) {
	a := New(Options{})
	if a.ID() != "alba_bs" || a.DisplayName("de") == "" || a.DisplayName("en") == a.DisplayName("de") {
		t.Error("ID/DisplayName")
	}
}

func TestSearchVariants(t *testing.T) {
	tests := map[string][]string{
		"Altstadtmarkt":        {"Altstadtmarkt", "Alt"},
		"Hauptstr.":            {"Hauptstr.", "Hauptstraße", "Haupt", "Hau"},
		"Hauptstraße":          {"Hauptstraße", "Hauptstr.", "Haupt", "Hau"},
		"Hauptstrasse":         {"Hauptstrasse", "Hauptstr.", "Haupt", "Hau"},
		"Am Fallersleber Tore": {"Am Fallersleber Tore"}, // the 3-letter net "Am " has only 2 letters
		"St. Leonhard":         {"St. Leonhard", "Sankt Leonhard"},
		"Sankt Leonhard":       {"Sankt Leonhard", "St. Leonhard", "San"},
		"Ab":                   nil,
	}
	for in, want := range tests {
		if got := searchVariants(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestResolveStreetWithSpaces(t *testing.T) {
	// Names with spaces go to ALBA as typed (URL-encoded by net/http).
	f := newFake(t)
	a := f.adapter(nil)
	got, err := a.Resolve(context.Background(), braunschweig, norm("Am Fallersleber Tore", "1", ""))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v %v", got, err)
	}
	if q := f.reqs[0].params["mf-trash-search"]; q != "Am Fallersleber Tore" {
		t.Errorf("search text %q", q)
	}
}
