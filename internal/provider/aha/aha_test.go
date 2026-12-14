package aha

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// fakeAha serves the recorded files in testdata/ like the real website does.
type fakeAha struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	gets     []url.Values
	posts    []url.Values
	times    []time.Time
	userAgnt []string
	// override lets a test replace the answer of one kind of request.
	override func(r *http.Request, form url.Values) (status int, body []byte, ok bool)
}

func newFake(t *testing.T) *fakeAha {
	f := &fakeAha{t: t}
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

func (f *fakeAha) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.times = append(f.times, time.Now())
	f.userAgnt = append(f.userAgnt, r.Header.Get("User-Agent"))
	var form url.Values
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		form = r.PostForm
		f.posts = append(f.posts, form)
	} else {
		f.gets = append(f.gets, r.URL.Query())
	}
	if f.override != nil {
		if status, body, ok := f.override(r, form); ok {
			w.WriteHeader(status)
			_, _ = w.Write(body)
			return
		}
	}
	write := func(name string) {
		_, _ = w.Write(file(f.t, name))
	}
	if r.Method == http.MethodGet {
		name := strings.ToLower(r.URL.Query().Get("gemeinde")) + "_" + r.URL.Query().Get("von") + "_letter.html"
		if _, err := os.Stat(filepath.Join("testdata", name)); err != nil {
			http.NotFound(w, r)
			return
		}
		write(name)
		return
	}
	streetID, _, _ := strings.Cut(form.Get("strasse"), "@")
	var prefix string
	switch streetID + "/" + form.Get("hausnr") {
	case "02105/1":
		prefix = "hannover_opernplatz_1"
	case "02105/99":
		prefix = "hannover_opernplatz_99"
	case "64383/1":
		prefix = "garbsen_rathausplatz_1"
	case "02105/7":
		if form.Get("ladeort") == "" {
			write("synthetic_multi_ladeort_search.html")
			return
		}
		prefix = "hannover_opernplatz_1"
	default:
		http.Error(w, "unknown address in fake", 500)
		return
	}
	switch {
	case form.Get("ical") != "":
		w.Header().Set("Content-Type", "text/calendar;charset=UTF-8")
		write(prefix + "_ical.ics")
	case form.Get("ladeort") != "":
		write(prefix + "_table.html")
	default:
		write(prefix + "_search.html")
	}
}

func (f *fakeAha) adapter(cache provider.StreetCache) *Adapter {
	return New(Options{BaseURL: f.srv.URL, Cache: cache, MinInterval: -1})
}

func (f *fakeAha) counts() (gets, posts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.gets), len(f.posts)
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

var (
	hannoverArea = coverage.Area{ID: "hannover", Name: "Hannover", ProviderParams: map[string]string{"gemeinde": "Hannover"}}
	garbsenArea  = coverage.Area{ID: "garbsen", Name: "Garbsen", ProviderParams: map[string]string{"gemeinde": "Garbsen"}}
	opernplatz   = provider.NormalizedAddress{ZIP: "30159", Municipality: "Hannover", Street: "Opernplatz", HouseNumber: "1"}
)

func TestResolve(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	got, err := a.Resolve(context.Background(), hannoverArea, opernplatz)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Address{{
		Provider: "aha",
		Params: map[string]string{
			"gemeinde": "Hannover", "von": "O", "strasse": "02105@Opernplatz / Mitte@Mitte",
			"hausnr": "1", "hausnraddon": "",
		},
		Label: "Opernplatz 1, Hannover",
		City:  "Hannover",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
	if g, p := f.counts(); g != 1 || p != 0 {
		t.Errorf("expected exactly one GET for the one letter page, got %d GET %d POST", g, p)
	}
	if q := f.gets[0]; q.Get("gemeinde") != "Hannover" || q.Get("von") != "O" {
		t.Errorf("wrong letter page requested: %v", q)
	}
	for _, ua := range f.userAgnt {
		if ua != "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)" {
			t.Errorf("wrong User-Agent %q", ua)
		}
	}
}

func TestResolveSpellingVariants(t *testing.T) {
	// The street index may write the name differently from aha ("Opernpl." vs "Opernplatz").
	f := newFake(t)
	a := f.adapter(nil)
	for _, street := range []string{"Opernpl.", "OPERNPLATZ", "  Opernplatz "} {
		n := opernplatz
		n.Street = street
		got, err := a.Resolve(context.Background(), hannoverArea, n)
		if err != nil || len(got) != 1 {
			t.Errorf("%q: got %d addresses, err %v", street, len(got), err)
		}
	}
}

func TestResolveSuffixIsPassedLowercase(t *testing.T) {
	a := newFake(t).adapter(nil)
	n := opernplatz
	n.Suffix = "B"
	got, err := a.Resolve(context.Background(), hannoverArea, n)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	if got[0].Params["hausnraddon"] != "b" || got[0].Label != "Opernplatz 1b, Hannover" {
		t.Errorf("got %v / %q", got[0].Params, got[0].Label)
	}
}

func TestResolveSeveralDistricts(t *testing.T) {
	a := newFake(t).adapter(nil)
	got, err := a.Resolve(context.Background(), hannoverArea, provider.NormalizedAddress{Municipality: "Hannover", Street: "Oderstraße", HouseNumber: "5"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d candidates, want 2", len(got))
	}
	labels := []string{got[0].Label, got[1].Label}
	want := []string{"Oderstr. 5, Hannover / Anderten", "Oderstr. 5, Hannover / Döhren"}
	if !reflect.DeepEqual(labels, want) {
		t.Errorf("labels %q, want %q", labels, want)
	}
	if got[0].Params["strasse"] == got[1].Params["strasse"] {
		t.Error("the two candidates must differ in their street id")
	}
}

func TestResolveNotFound(t *testing.T) {
	// Neues Rathaus, Trammplatz 2: not in aha's list at all.
	a := newFake(t).adapter(nil)
	got, err := a.Resolve(context.Background(), hannoverArea, provider.NormalizedAddress{Municipality: "Hannover", Street: "Trammplatz", HouseNumber: "2"})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v; want no candidates and no error", got, err)
	}
}

func TestResolveInputProblems(t *testing.T) {
	a := newFake(t).adapter(nil)
	ctx := context.Background()
	if _, err := a.Resolve(ctx, coverage.Area{}, opernplatz2("")); err == nil {
		t.Error("missing municipality must be an error")
	}
	n := opernplatz
	n.HouseNumber = ""
	if _, err := a.Resolve(ctx, hannoverArea, n); err == nil {
		t.Error("missing house number must be an error")
	}
	// A street that cannot be on any letter page: no request, no candidates.
	n = opernplatz
	n.Street = "12 Apostel"
	got, err := a.Resolve(ctx, hannoverArea, n)
	if err != nil || got != nil {
		t.Errorf("got %v, %v", got, err)
	}
	// The municipality of the address is used when the area has no preset.
	got, err = a.Resolve(ctx, coverage.Area{}, opernplatz)
	if err != nil || len(got) != 1 {
		t.Errorf("fallback to address municipality failed: %v %v", got, err)
	}
}

func opernplatz2(m string) provider.NormalizedAddress {
	n := opernplatz
	n.Municipality = m
	return n
}

func TestStreetCache(t *testing.T) {
	f := newFake(t)
	cache := newMemCache()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: f.srv.URL, Cache: cache, MinInterval: -1, Now: func() time.Time { return now }})
	ctx := context.Background()

	if _, err := a.Resolve(ctx, hannoverArea, opernplatz); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.data["aha|gemeinde:Hannover:O"]; !ok {
		t.Fatalf("street list not cached under the expected scope: %v", keys(cache.data))
	}
	if _, err := a.Resolve(ctx, hannoverArea, opernplatz); err != nil {
		t.Fatal(err)
	}
	if g, _ := f.counts(); g != 1 {
		t.Errorf("second call must come from the cache, but there were %d GETs", g)
	}

	// After 8 days the list is refreshed ...
	now = now.Add(8 * 24 * time.Hour)
	if _, err := a.Resolve(ctx, hannoverArea, opernplatz); err != nil {
		t.Fatal(err)
	}
	if g, _ := f.counts(); g != 2 {
		t.Errorf("expired cache must be refreshed, GETs: %d", g)
	}

	// ... but if the website is down, the old list is still used.
	now = now.Add(8 * 24 * time.Hour)
	f.override = func(*http.Request, url.Values) (int, []byte, bool) { return 503, []byte("down"), true }
	got, err := a.Resolve(ctx, hannoverArea, opernplatz)
	if err != nil || len(got) != 1 {
		t.Errorf("stale cache should save the request: %v %v", got, err)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestNextStepSingleLadeort(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	cands, err := a.Resolve(ctx, hannoverArea, opernplatz)
	if err != nil {
		t.Fatal(err)
	}
	step, addr, err := a.NextStep(ctx, hannoverArea, cands[0], nil)
	if err != nil {
		t.Fatal(err)
	}
	if step.Kind != provider.StepDone {
		t.Fatalf("step %+v, want done", step)
	}
	if addr.Key != "aha:hannover:02105-0001" {
		t.Errorf("key %q", addr.Key)
	}
	if addr.Params["ladeort"] != "02105-0001 " {
		t.Errorf("ladeort %q must keep its trailing space", addr.Params["ladeort"])
	}
	if cands[0].Params["ladeort"] != "" {
		t.Error("NextStep must not change the address it was given")
	}
	// What the adapter sent: the form fields of the real page.
	p := f.posts[0]
	for k, v := range map[string]string{
		"gemeinde": "Hannover", "aktuelle_gemeinde": "Hannover", "von": "O", "hausnr": "1",
		"strasse": "02105@Opernplatz / Mitte@Mitte", "anzeigen": "Suchen",
	} {
		if p.Get(k) != v {
			t.Errorf("field %s = %q, want %q", k, p.Get(k), v)
		}
	}
}

func TestNextStepHouseNumberDoesNotExist(t *testing.T) {
	a := newFake(t).adapter(nil)
	ctx := context.Background()
	cands, _ := a.Resolve(ctx, hannoverArea, opernplatz)
	addr := cands[0]
	addr.Params["hausnr"] = "99"
	_, _, err := a.NextStep(ctx, hannoverArea, addr, nil)
	if !errors.Is(err, provider.ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestNextStepSeveralLadeorte(t *testing.T) {
	// Uses the hand-written fixture; see testdata/README.md.
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	cands, _ := a.Resolve(ctx, hannoverArea, opernplatz)
	addr := cands[0]
	addr.Params["hausnr"] = "7"

	step, _, err := a.NextStep(ctx, hannoverArea, addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	if step.Kind != provider.StepChoice || step.ID != "ladeort" {
		t.Fatalf("step %+v", step)
	}
	want := []provider.Option{
		{ID: "02105-0007 ", Label: "Opernplatz 7, Vorderhaus"},
		{ID: "02105-0107 ", Label: "Opernplatz 7, Hinterhaus"},
	}
	if !reflect.DeepEqual(step.Options, want) {
		t.Fatalf("options %#v", step.Options)
	}
	_, posts := f.counts()

	step, final, err := a.NextStep(ctx, hannoverArea, addr, []provider.Answer{{StepID: "ladeort", OptionID: "02105-0107 "}})
	if err != nil || step.Kind != provider.StepDone {
		t.Fatal(step, err)
	}
	if _, p := f.counts(); p != posts {
		t.Error("answering the question must not need another request")
	}
	if final.Key != "aha:hannover:02105-0107" || final.Params["ladeort"] != "02105-0107 " {
		t.Errorf("final %q %q", final.Key, final.Params["ladeort"])
	}
	// The same answer with the trailing space lost on the way gives the same Key.
	_, again, _ := a.NextStep(ctx, hannoverArea, addr, []provider.Answer{{StepID: "ladeort", OptionID: "02105-0107"}})
	if again.Key != final.Key {
		t.Errorf("keys differ: %q vs %q", again.Key, final.Key)
	}
}

func resolveAndFinish(t *testing.T, a *Adapter, area coverage.Area, n provider.NormalizedAddress) provider.Address {
	t.Helper()
	ctx := context.Background()
	cands, err := a.Resolve(ctx, area, n)
	if err != nil || len(cands) != 1 {
		t.Fatalf("resolve: %v %v", cands, err)
	}
	step, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil || step.Kind != provider.StepDone {
		t.Fatalf("next step: %v %v", step, err)
	}
	return addr
}

func p(day string, typ waste.Type, raw string, shifted bool) provider.Pickup {
	return provider.Pickup{Day: day, Type: typ, RawLabel: raw, Shifted: shifted}
}

func TestFetchHannoverMergesIcsAndTable(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	addr := resolveAndFinish(t, a, hannoverArea, opernplatz)
	f.posts = nil

	got, err := a.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	// The ICS holds the rest of 2026, the table adds the first dates of 2027:
	// that is the bridge over the turn of the year.
	want := []provider.Pickup{
		p("2026-12-17", waste.Residual, "Restabfall", false),
		p("2026-12-17", waste.Packaging, "Leichtverpackungen", false),
		p("2026-12-23", waste.Residual, "Restabfall", true),
		p("2026-12-23", waste.Paper, "Papier", true),
		p("2026-12-31", waste.Residual, "Restabfall", true),
		p("2026-12-31", waste.Packaging, "Leichtverpackungen", true),
		p("2027-01-07", waste.Paper, "Papier", false),
		p("2027-01-14", waste.Packaging, "Leichtverpackungen", false),
		p("2027-01-21", waste.Paper, "Papier", false),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got:\n%v\nwant:\n%v", got, want)
	}
	if len(f.posts) != 2 {
		t.Fatalf("expected 2 POSTs (page + ICS), got %d", len(f.posts))
	}
	for i, form := range f.posts {
		if form.Get("ladeort") != "02105-0001 " {
			t.Errorf("POST %d: ladeort %q lost its trailing space", i, form.Get("ladeort"))
		}
	}
	if f.posts[1].Get("ical") != "ICAL Jahresübersicht 2026" {
		t.Errorf("ical button value %q is taken from the page", f.posts[1].Get("ical"))
	}
}

func TestFetchGarbsenUmland(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	addr := resolveAndFinish(t, a, garbsenArea, provider.NormalizedAddress{ZIP: "30823", Municipality: "Garbsen", Street: "Rathausplatz", HouseNumber: "1"})
	if addr.Key != "aha:garbsen:64383-0001" || addr.City != "Garbsen" {
		t.Errorf("key %q city %q", addr.Key, addr.City)
	}
	got, err := a.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	has := func(want provider.Pickup) {
		t.Helper()
		for _, g := range got {
			if g == want {
				return
			}
		}
		t.Errorf("missing %v in %v", want, got)
	}
	// ICS label has no size, the table label has: the ICS entry wins on days both know.
	has(p("2026-12-14", waste.Residual, "Restabfall 660/1.100 Liter", false))
	has(p("2026-12-19", waste.Residual, "Restabfall 660/1.100 Liter", true))
	has(p("2026-12-14", waste.Packaging, "Leichtverpackungen", false)) // the REMONDIS note does not matter
	has(p("2027-01-07", waste.ChristmasTree, "Weihnachtsbäume", false))
	has(p("2027-01-21", waste.ChristmasTree, "Weihnachtsbäume", false))
	has(p("2027-01-07", waste.Paper, "Papier 2", false))
	for _, g := range got {
		if g.Type == waste.Other {
			t.Errorf("unexpected unknown type: %v", g)
		}
	}
	// Sorted and without duplicates (Papier and Papier 2 both on 2026-12-23).
	seen := map[string]bool{}
	for i, g := range got {
		k := g.Day + g.Type.Key()
		if seen[k] {
			t.Errorf("duplicate %s", k)
		}
		seen[k] = true
		if i > 0 && got[i-1].Day > g.Day {
			t.Error("not sorted by day")
		}
	}
}

func TestFetchWithoutIcsButton(t *testing.T) {
	// Around New Year aha may show no ICS button at all (the 2027 one is commented
	// out right now). The table alone must still give dates.
	f := newFake(t)
	a := f.adapter(nil)
	addr := resolveAndFinish(t, a, hannoverArea, opernplatz)
	f.override = func(_ *http.Request, form url.Values) (int, []byte, bool) {
		if form.Get("ladeort") != "" && form.Get("ical") == "" {
			page := strings.ReplaceAll(string(file(t, "hannover_opernplatz_1_table.html")), `name="ical"`, `name="nothing"`)
			return 200, []byte(page), true
		}
		return 0, nil, false
	}
	got, err := a.Fetch(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 9 || got[0].Day != "2026-12-17" || got[len(got)-1].Day != "2027-01-21" {
		t.Errorf("got %v", got)
	}
}

func TestFetchTwoIcsButtons(t *testing.T) {
	// When the next year's calendar appears, both buttons are read.
	f := newFake(t)
	a := f.adapter(nil)
	addr := resolveAndFinish(t, a, hannoverArea, opernplatz)
	f.posts = nil
	f.override = func(_ *http.Request, form url.Values) (int, []byte, bool) {
		if form.Get("ladeort") != "" && form.Get("ical") == "" {
			page := strings.ReplaceAll(string(file(t, "hannover_opernplatz_1_table.html")),
				`<!-- <button class="btn btn-secondary mb-2" name="ical" value="ICAL Jahresübersicht 2027"`,
				`<button class="btn btn-secondary mb-2" name="ical" value="ICAL Jahresübersicht 2027"`)
			return 200, []byte(page), true
		}
		return 0, nil, false
	}
	if _, err := a.Fetch(context.Background(), addr); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 3 || f.posts[2].Get("ical") != "ICAL Jahresübersicht 2027" {
		t.Errorf("expected page + 2 ICS requests, got %d POSTs", len(f.posts))
	}
}

func TestFetchEmptyIsAnError(t *testing.T) {
	a := newFake(t).adapter(nil)
	addr := provider.Address{Provider: "aha", Params: map[string]string{
		"gemeinde": "Hannover", "von": "O", "strasse": "02105@Opernplatz / Mitte@Mitte", "hausnr": "99", "hausnraddon": "",
	}}
	_, err := a.Fetch(context.Background(), addr)
	if !errors.Is(err, ErrNoPickups) {
		t.Fatalf("got %v, want ErrNoPickups", err)
	}
}

func TestFetchEmptyCalendarAndNoTableIsAnError(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	addr := resolveAndFinish(t, a, hannoverArea, opernplatz)
	f.override = func(_ *http.Request, form url.Values) (int, []byte, bool) {
		if form.Get("ical") != "" {
			return 200, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nEND:VCALENDAR\r\n"), true
		}
		page := strings.ReplaceAll(string(file(t, "hannover_opernplatz_1_table.html")), "table-abfuhr", "something-else")
		return 200, []byte(page), true
	}
	if _, err := a.Fetch(context.Background(), addr); !errors.Is(err, ErrNoPickups) {
		t.Fatalf("got %v, want ErrNoPickups", err)
	}
}

func TestLayoutChangeIsLoud(t *testing.T) {
	f := newFake(t)
	a := f.adapter(nil)
	ctx := context.Background()
	addr := resolveAndFinish(t, a, hannoverArea, opernplatz)

	f.override = func(*http.Request, url.Values) (int, []byte, bool) {
		return 200, []byte("<html><body><h1>Wartungsarbeiten</h1></body></html>"), true
	}
	if _, err := New(Options{BaseURL: f.srv.URL, MinInterval: -1}).Resolve(ctx, hannoverArea, opernplatz); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("Resolve: %v", err)
	}
	if _, _, err := a.NextStep(ctx, hannoverArea, addr, nil); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("NextStep: %v", err)
	}
	if _, err := a.Fetch(ctx, addr); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("Fetch: %v", err)
	}

	// The ICS download answering with HTML instead of a calendar.
	f.override = func(_ *http.Request, form url.Values) (int, []byte, bool) {
		if form.Get("ical") != "" {
			return 200, []byte("<html>Fehler</html>"), true
		}
		return 0, nil, false
	}
	if _, err := a.Fetch(ctx, addr); !errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("Fetch with HTML instead of ICS: %v", err)
	}
}

func TestHTTPErrors(t *testing.T) {
	f := newFake(t)
	f.override = func(*http.Request, url.Values) (int, []byte, bool) { return 500, []byte("boom"), true }
	a := f.adapter(nil)
	_, err := a.Resolve(context.Background(), hannoverArea, opernplatz)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "Opernplatz") {
		t.Error("errors must not contain the street")
	}
}

func TestSearchStreets(t *testing.T) {
	a := newFake(t).adapter(nil)
	ctx := context.Background()
	got, err := a.SearchStreets(ctx, hannoverArea, "opern")
	if err != nil || !reflect.DeepEqual(got, []string{"Opernplatz"}) {
		t.Errorf("got %v %v", got, err)
	}
	// Oderstr. exists in two districts but is offered once.
	got, _ = a.SearchStreets(ctx, hannoverArea, "Oderstr")
	if !reflect.DeepEqual(got, []string{"Oderstr."}) {
		t.Errorf("got %v", got)
	}
	got, _ = a.SearchStreets(ctx, hannoverArea, "Östb")
	if len(got) != 1 || got[0] != "Östbergweg" {
		t.Errorf("got %v", got)
	}
	got, _ = a.SearchStreets(ctx, hannoverArea, "Oxyzzy")
	if len(got) != 0 {
		t.Errorf("got %v", got)
	}
	if got, err = a.SearchStreets(ctx, hannoverArea, "  "); err != nil || got != nil {
		t.Errorf("empty query: %v %v", got, err)
	}
	if _, err := a.SearchStreets(ctx, coverage.Area{}, "Oper"); err == nil {
		t.Error("missing municipality must be an error")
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
		go func() {
			defer wg.Done()
			_, _ = a.SearchStreets(ctx, hannoverArea, "Oper")
		}()
	}
	wg.Wait()
	if len(f.times) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(f.times))
	}
	for i := 1; i < len(f.times); i++ {
		if gap := f.times[i].Sub(f.times[i-1]); gap < 100*time.Millisecond {
			t.Errorf("requests %d and %d only %v apart", i-1, i, gap)
		}
	}
}

func TestRateLimitRespectsContext(t *testing.T) {
	f := newFake(t)
	a := New(Options{BaseURL: f.srv.URL, MinInterval: time.Hour})
	if _, err := a.SearchStreets(context.Background(), hannoverArea, "Oper"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := a.SearchStreets(ctx, hannoverArea, "Oper"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want a deadline error instead of waiting an hour", err)
	}
}

func TestIDAndDisplayName(t *testing.T) {
	a := New(Options{})
	if a.ID() != "aha" || a.DisplayName("de") == "" || a.DisplayName("en") == a.DisplayName("de") {
		t.Error("ID/DisplayName")
	}
}
