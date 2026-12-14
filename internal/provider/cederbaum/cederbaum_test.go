package cederbaum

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

// fakeSite serves one page like cederbaum.de does and counts the requests.
type fakeSite struct {
	srv *httptest.Server
	mu  sync.Mutex
	// body is what is served; status overrides the HTTP status when not 0.
	body   []byte
	status int
	reqs   int
	agents []string
	times  []time.Time
}

func newSite(t *testing.T, body []byte) *fakeSite {
	f := &fakeSite{body: body}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reqs++
		f.agents = append(f.agents, r.Header.Get("User-Agent"))
		f.times = append(f.times, time.Now())
		if f.status != 0 {
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte("down"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		_, _ = w.Write(f.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSite) requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs
}

func (f *fakeSite) set(body []byte, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.body, f.status = body, status
}

func (f *fakeSite) adapter(cache provider.StreetCache) *Adapter {
	return New(Options{BaseURL: f.srv.URL, Cache: cache, MinInterval: -1})
}

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "blaue_tonne.html"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// synthPage writes a page in the layout of the real one from labels and date strings
// ("dd.mm.yyyy,..."). It is used for situations the live page does not show today
// (empty entries, re-ordered list, broken layout).
func synthPage(labels []string, rate []string) []byte {
	var b strings.Builder
	b.WriteString("<html><body><script>var rate = [")
	for i, r := range rate {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "%q", r)
	}
	b.WriteString("];</script><form><select name=\"streets\"><option value=\"-1\">Wählen Sie Ihre Straße aus</option>")
	for i, l := range labels {
		fmt.Fprintf(&b, "<option value='%d'>%s</option>", i, l)
	}
	b.WriteString("</select></form></body></html>")
	return []byte(b.String())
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

var area = coverage.Area{ID: "braunschweig", Name: "Braunschweig"}

func addr(street, number, suffix string) provider.NormalizedAddress {
	return provider.NormalizedAddress{ZIP: "38100", Municipality: "Braunschweig", Street: street, HouseNumber: number, Suffix: suffix}
}

func labels(as []provider.Address) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Params["label"])
	}
	return out
}

func TestParseFixture(t *testing.T) {
	entries, err := parsePage(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	// 174 options in the file, 6 of them are the trailing-space twins of another one.
	if len(entries) != 168 {
		t.Errorf("%d entries, want 168", len(entries))
	}
	byLabel := map[string][]string{}
	for _, e := range entries {
		if e.Label != strings.TrimSpace(e.Label) {
			t.Errorf("label %q is not trimmed", e.Label)
		}
		if _, dup := byLabel[e.Label]; dup {
			t.Errorf("label %q appears twice", e.Label)
		}
		byLabel[e.Label] = e.Dates
	}
	want := []string{"2026-10-26", "2026-11-23", "2026-12-19", "2027-01-18"}
	if got := byLabel["Altstadtmarkt"]; !reflect.DeepEqual(got, want) {
		t.Errorf("Altstadtmarkt dates %v, want %v", got, want)
	}
	if got := byLabel["Adolfstr. 31-42"]; len(got) != 5 || got[0] != "2026-10-09" || got[4] != "2027-01-29" {
		t.Errorf("Adolfstr. 31-42 dates %v", got)
	}
}

func TestSplitLabel(t *testing.T) {
	tests := []struct {
		label  string
		name   string
		ranges []numRange
		ok     bool
	}{
		{"Abelnkarre", "Abelnkarre", nil, true},
		{"Adolfstr. 31-42", "Adolfstr.", []numRange{{31, 42}}, true},
		{"Adolfstr. 1-28 / 43-66", "Adolfstr.", []numRange{{1, 28}, {43, 66}}, true},
		{"Am Sportplatz 17", "Am Sportplatz", []numRange{{17, 17}}, true},
		{"Bundesallee 50 / 100-150", "Bundesallee", []numRange{{50, 50}, {100, 150}}, true},
		{"Leonhardstr. 1-29 A / 46-63", "Leonhardstr.", []numRange{{1, 29}, {46, 63}}, true},
		{"Zimmerstr. 1-5 a / 24-27", "Zimmerstr.", []numRange{{1, 5}, {24, 27}}, true},
		{"Peiner Str.101-177", "Peiner Str.", []numRange{{101, 177}}, true},
		{"Salzdahlumer Str 301-319", "Salzdahlumer Str", []numRange{{301, 319}}, true},
		{"Celler Heerstr. 1-8 / 9-175", "Celler Heerstr.", []numRange{{1, 8}, {9, 175}}, true},
		// not understood: the street name is still split off, ok is false
		{"Musterweg 10 gerade", "Musterweg", nil, false},
		{"Musterweg 9-3", "Musterweg", nil, false},
		{"123", "123", nil, false},
	}
	for _, tt := range tests {
		name, ranges, ok := splitLabel(tt.label)
		if name != tt.name || ok != tt.ok || !reflect.DeepEqual(ranges, tt.ranges) {
			t.Errorf("splitLabel(%q) = %q %v %v, want %q %v %v", tt.label, name, ranges, ok, tt.name, tt.ranges, tt.ok)
		}
	}
}

func TestResolve(t *testing.T) {
	f := newSite(t, fixture(t))
	a := f.adapter(nil)
	ctx := context.Background()
	tests := []struct {
		name string
		in   provider.NormalizedAddress
		want []string // labels, in page order
	}{
		{"single section", addr("Altstadtmarkt", "7", ""), []string{"Altstadtmarkt"}},
		{"index spelling Straße vs Str.", addr("Adolfstraße", "31", ""), []string{"Adolfstr. 31-42"}},
		{"first number of a range", addr("Adolfstraße", "1", ""), []string{"Adolfstr. 1-28 / 43-66"}},
		{"last number of a range", addr("Adolfstraße", "28", ""), []string{"Adolfstr. 1-28 / 43-66"}},
		{"second part of a range list", addr("Adolfstraße", "43", ""), []string{"Adolfstr. 1-28 / 43-66"}},
		{"last number of range list", addr("Adolfstraße", "66", ""), []string{"Adolfstr. 1-28 / 43-66"}},
		{"suffix is ignored", addr("Adolfstraße", "12", "a"), []string{"Adolfstr. 1-28 / 43-66"}},
		{"number in the gap", addr("Adolfstraße", "29", ""), []string{"Adolfstr. 1-28 / 43-66", "Adolfstr. 31-42"}},
		{"number above all ranges", addr("Adolfstraße", "67", ""), []string{"Adolfstr. 1-28 / 43-66", "Adolfstr. 31-42"}},
		{"no number", addr("Adolfstraße", "", ""), []string{"Adolfstr. 1-28 / 43-66", "Adolfstr. 31-42"}},
		{"unknown street", addr("Musterstraße", "1", ""), nil},
		{"empty street", addr("", "1", ""), nil},
		{"umlaut street, one section", addr("Äckernkamp", "3", ""), []string{"Äckernkamp"}},
		{"ß spelled ss", addr("Am Gaussberg", "3", ""), []string{"Am Gaußberg"}},
		{"Straße vs Str. in Cederbaum's own ß", addr("Hermann-Rautmann-Str.", "3", ""), []string{"Hermann-Rautmann-Straße"}},
		{"trailing-space twin is one section", addr("Am Hasengarten", "4", ""), []string{"Am Hasengarten"}},
		// plain label next to numbered ones is never "the rest of the street"
		{"plain label is skipped when a range matches", addr("Bültenweg", "20", ""), []string{"Bültenweg 19-76"}},
		{"plain label offered when nothing matches", addr("Bültenweg", "100", ""), []string{"Bültenweg", "Bültenweg 1-18 / 77-95", "Bültenweg 19-76"}},
		{"single number label", addr("Am Sportplatz", "17", ""), []string{"Am Sportplatz 17"}},
		{"single number label, other number", addr("Am Sportplatz", "5", ""), []string{"Am Sportplatz", "Am Sportplatz 17"}},
		{"single number inside a list", addr("Bundesallee", "50", ""), []string{"Bundesallee 50 / 100-150"}},
		{"range after single number", addr("Bundesallee", "120", ""), []string{"Bundesallee 50 / 100-150"}},
		{"letter after range end: 29b is inside 1-29 A", addr("Leonhardstraße", "29", "b"), []string{"Leonhardstr. 1-29 A / 46-63"}},
		{"letter after range end, lower case", addr("Zimmerstraße", "5", "a"), []string{"Zimmerstr. 1-5 a / 24-27"}},
		{"overlapping ranges with identical dates: first one", addr("Cyriaksring", "40", ""), []string{"Cyriaksring 35-61"}},
		{"same section spelled with and without space", addr("Peiner Straße", "150", ""), []string{"Peiner Str. 101-177"}},
		{"overlapping ranges with different dates: user picks", addr("Wendenring", "22", ""), []string{"Wendenring 1-20 / 25-40", "Wendenring 1-5 / 10-23", "Wendenring 21-23"}},
	}
	for _, tt := range tests {
		got, err := a.Resolve(ctx, area, tt.in)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if !reflect.DeepEqual(labels(got), tt.want) {
			t.Errorf("%s: got %q, want %q", tt.name, labels(got), tt.want)
		}
	}
}

func TestResolveAddressFields(t *testing.T) {
	a := newSite(t, fixture(t)).adapter(nil)
	got, err := a.Resolve(context.Background(), area, addr("Adolfstraße", "31", ""))
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	want := provider.Address{
		Provider: "cederbaum_bs",
		Key:      "cederbaum_bs:Adolfstr. 31-42",
		Params:   map[string]string{"label": "Adolfstr. 31-42"},
		Label:    "Adolfstr. 31-42, Braunschweig",
		City:     "Braunschweig",
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("got %+v, want %+v", got[0], want)
	}
}

func TestResolveSingleRangedSectionIgnoresNumber(t *testing.T) {
	site := newSite(t, synthPage([]string{"Testweg 1-10"}, []string{"01.10.2026,29.10.2026,26.11.2026"}))
	got, err := site.adapter(nil).Resolve(context.Background(), area, addr("Testweg", "99", ""))
	if err != nil || len(got) != 1 || got[0].Params["label"] != "Testweg 1-10" {
		t.Errorf("got %v %v: one section means that one, whatever the number", got, err)
	}
}

func TestResolveUnreadableRangesGivesCandidates(t *testing.T) {
	site := newSite(t, synthPage(
		[]string{"Testweg 1-10", "Testweg 11 bis 20 gerade"},
		[]string{"01.10.2026,29.10.2026,26.11.2026", "02.10.2026,30.10.2026,27.11.2026"}))
	got, err := site.adapter(nil).Resolve(context.Background(), area, addr("Testweg", "5", ""))
	if err != nil {
		t.Fatal(err)
	}
	// Number 5 fits the first label, but the second one cannot be read, so we cannot
	// know it is not meant: ask the user.
	if want := []string{"Testweg 1-10", "Testweg 11 bis 20 gerade"}; !reflect.DeepEqual(labels(got), want) {
		t.Errorf("got %q, want %q", labels(got), want)
	}
}

func TestNextStepIsDone(t *testing.T) {
	a := newSite(t, fixture(t)).adapter(nil)
	ctx := context.Background()
	cands, _ := a.Resolve(ctx, area, addr("Adolfstraße", "31", ""))
	step, final, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil || step.Kind != provider.StepDone || len(step.Options) != 0 {
		t.Fatalf("step %+v err %v", step, err)
	}
	if !reflect.DeepEqual(final, cands[0]) {
		t.Errorf("final %+v differs from candidate %+v", final, cands[0])
	}
	// If the Params got lost somewhere, the Key still carries the label.
	_, final, err = a.NextStep(ctx, area, provider.Address{Provider: ProviderID, Key: "cederbaum_bs:Adolfstr. 31-42"}, nil)
	if err != nil || final.Params["label"] != "Adolfstr. 31-42" || final.Label != "Adolfstr. 31-42, Braunschweig" {
		t.Errorf("rebuilt %+v err %v", final, err)
	}
	if _, _, err := a.NextStep(ctx, area, provider.Address{}, nil); err == nil {
		t.Error("an address without a label must be an error")
	}
}

func TestSearchStreets(t *testing.T) {
	site := newSite(t, fixture(t))
	a := site.adapter(nil)
	ctx := context.Background()
	tests := []struct {
		query string
		want  []string
	}{
		{"adolf", []string{"Adolf-Bingel-Str.", "Adolfstr."}},
		{"ADOLFSTRASSE", []string{"Adolfstr."}},
		{"ab", nil},                            // shorter than 3 characters
		{"  a ", nil},                          // still shorter after trimming
		{"gaussberg", []string{"Am Gaußberg"}}, // contains, ss for ß
		{"rautmann", []string{"Hermann-Rautmann-Straße"}},
		{"mühlenpf", []string{"Mühlenpfordtstr."}}, // a street with two sections is listed once
		{"muhlenpf", []string{"Mühlenpfordtstr."}}, // umlaut typed without dots
		{"Zzzqxqx", nil},
	}
	for _, tt := range tests {
		got, err := a.SearchStreets(ctx, area, tt.query)
		if err != nil {
			t.Errorf("%q: %v", tt.query, err)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%q: got %q, want %q", tt.query, got, tt.want)
		}
	}
	got, _ := a.SearchStreets(ctx, area, "str.")
	if len(got) == 0 || len(got) > maxSearchResults {
		t.Errorf("a broad query must return 1..%d names, got %d", maxSearchResults, len(got))
	}
	for _, n := range got {
		if strings.ContainsAny(n, "0123456789") {
			t.Errorf("%q still contains house numbers", n)
		}
	}
}

func TestSearchStreetsFuzzyFallback(t *testing.T) {
	a := newSite(t, fixture(t)).adapter(nil)
	got, err := a.SearchStreets(context.Background(), area, "Altstadtmarck")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0] != "Altstadtmarkt" {
		t.Errorf("typo not tolerated: %q", got)
	}
}

func TestFetch(t *testing.T) {
	a := newSite(t, fixture(t)).adapter(nil)
	ctx := context.Background()
	cands, _ := a.Resolve(ctx, area, addr("Altstadtmarkt", "7", ""))
	got, err := a.Fetch(ctx, cands[0])
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Pickup{
		{Day: "2026-10-26", Type: waste.Paper, RawLabel: "Blaue Tonne"},
		{Day: "2026-11-23", Type: waste.Paper, RawLabel: "Blaue Tonne"},
		// Saturday, while the street is collected on Mondays: moved by Cederbaum for Christmas.
		{Day: "2026-12-19", Type: waste.Paper, RawLabel: "Blaue Tonne", Shifted: true},
		{Day: "2027-01-18", Type: waste.Paper, RawLabel: "Blaue Tonne"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestFetchUnknownLabelAndEmptyEntry(t *testing.T) {
	site := newSite(t, synthPage([]string{"Leerweg", "Vollweg"}, []string{"", "01.10.2026,29.10.2026,26.11.2026"}))
	a := site.adapter(nil)
	ctx := context.Background()
	if _, err := a.Fetch(ctx, address("Leerweg")); !errors.Is(err, ErrNoPickups) {
		t.Errorf("empty entry: %v, want ErrNoPickups", err)
	}
	if _, err := a.Fetch(ctx, address("Gibtesnicht")); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("unknown label: %v, want ErrNotFound", err)
	}
	if _, err := a.Fetch(ctx, provider.Address{}); err == nil {
		t.Error("an address without a label must be an error")
	}
	// Resolve still knows the street with the empty entry (the user may need to see it).
	if got, _ := a.Resolve(ctx, area, addr("Leerweg", "1", "")); len(got) != 1 {
		t.Errorf("Resolve: %v", got)
	}
	// FetchAll leaves it out quietly.
	all, err := a.FetchAll(ctx)
	if err != nil || len(all) != 1 || all["cederbaum_bs:Vollweg"] == nil {
		t.Errorf("FetchAll: %v %v", keysOf(all), err)
	}
}

func keysOf(m map[string][]provider.Pickup) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestFetchAllIsOneRequest(t *testing.T) {
	site := newSite(t, fixture(t))
	a := site.adapter(newMemCache())
	all, err := a.FetchAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := site.requests(); n != 1 {
		t.Errorf("%d requests, want exactly 1", n)
	}
	if len(all) != 168 {
		t.Errorf("%d addresses, want 168", len(all))
	}
	for k, ps := range all {
		if !strings.HasPrefix(k, "cederbaum_bs:") || len(ps) == 0 {
			t.Errorf("key %q with %d pickups", k, len(ps))
		}
		for _, p := range ps {
			if p.Type != waste.Paper || len(p.Day) != 10 {
				t.Errorf("%q: odd pickup %+v", k, p)
			}
		}
	}
	// Keys are the same as the ones Resolve hands out.
	cands, _ := a.Resolve(context.Background(), area, addr("Adolfstraße", "31", ""))
	if _, ok := all[cands[0].Key]; !ok {
		t.Errorf("key %q from Resolve is not in FetchAll", cands[0].Key)
	}
	// The trailing-space twins are one key.
	if _, ok := all["cederbaum_bs:Am Hasengarten"]; !ok {
		t.Error("Am Hasengarten missing")
	}
	for k := range all {
		if k != strings.TrimSpace(k) {
			t.Errorf("key %q is not trimmed", k)
		}
	}
}

// The array index shifts whenever Cederbaum edits the list. The same labels in a
// different order (and with different array positions) must still give the same dates.
func TestIndexShiftRobustness(t *testing.T) {
	entries, err := parsePage(fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	var labelsRev, rateRev []string
	for i := len(entries) - 1; i >= 0; i-- {
		labelsRev = append(labelsRev, entries[i].Label)
		var ds []string
		for _, d := range entries[i].Dates {
			ds = append(ds, d[8:10]+"."+d[5:7]+"."+d[0:4])
		}
		rateRev = append(rateRev, strings.Join(ds, ","))
	}
	orig := newSite(t, fixture(t)).adapter(nil)
	shifted := newSite(t, synthPage(labelsRev, rateRev)).adapter(nil)
	ctx := context.Background()

	a1, err := orig.FetchAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := shifted.FetchAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a1, a2) {
		t.Error("the same labels in another order gave different dates")
	}
	// A stored address (label only) still finds its dates.
	got, err := shifted.Fetch(ctx, address("Adolfstr. 31-42"))
	if err != nil || len(got) != 5 || got[0].Day != "2026-10-09" {
		t.Errorf("Fetch after reorder: %v %v", got, err)
	}
}

func TestUnexpectedPages(t *testing.T) {
	good := fixture(t)
	noRate := bytes.Replace(good, []byte("var rate"), []byte("var other"), 1)
	noSelect := bytes.Replace(good, []byte(`name="streets"`), []byte(`name="orte"`), 1)
	var shortRate []byte
	{
		l := []string{"A-Weg", "B-Weg"}
		shortRate = synthPage(l, []string{"01.10.2026,29.10.2026"}) // option 1 has no array entry
	}
	latin1 := bytes.Replace(good, []byte("Wählen"), []byte("W\xe4hlen"), 1)
	tests := map[string][]byte{
		"no rate array":              noRate,
		"no street select":           noSelect,
		"index beyond the array":     shortRate,
		"not UTF-8":                  latin1,
		"nothing has dates":          synthPage([]string{"A-Weg"}, []string{""}),
		"unreadable date only":       synthPage([]string{"A-Weg"}, []string{"32.13.2026,01.10.2026"}),
		"html without the widget":    []byte("<html><body>Wartungsarbeiten</body></html>"),
		"empty answer":               nil,
		"rate is not a string array": []byte(`<script>var rate = [1,2];</script><select name="streets"><option value='0'>A</option></select>`),
	}
	for name, body := range tests {
		site := newSite(t, body)
		a := site.adapter(nil)
		ctx := context.Background()
		if _, err := a.FetchAll(ctx); !errors.Is(err, ErrUnexpectedPage) {
			t.Errorf("%s: FetchAll err %v, want ErrUnexpectedPage", name, err)
		}
		if _, err := a.Resolve(ctx, area, addr("A-Weg", "1", "")); !errors.Is(err, ErrUnexpectedPage) {
			t.Errorf("%s: Resolve err %v, want ErrUnexpectedPage", name, err)
		}
		if _, err := a.Fetch(ctx, address("A-Weg")); !errors.Is(err, ErrUnexpectedPage) {
			t.Errorf("%s: Fetch err %v, want ErrUnexpectedPage", name, err)
		}
	}
}

func TestHTTPErrorsAreErrors(t *testing.T) {
	site := newSite(t, fixture(t))
	site.set(nil, 503)
	a := site.adapter(nil)
	if _, err := a.FetchAll(context.Background()); err == nil || errors.Is(err, ErrUnexpectedPage) {
		t.Errorf("503 gave %v", err)
	}
	if _, err := a.Resolve(context.Background(), area, addr("Altstadtmarkt", "1", "")); err == nil {
		t.Error("503 must not look like 'street not found'")
	}
}

func TestCache(t *testing.T) {
	site := newSite(t, fixture(t))
	cache := newMemCache()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	a := New(Options{BaseURL: site.srv.URL, Cache: cache, MinInterval: -1, Now: func() time.Time { return now }})
	ctx := context.Background()

	if _, err := a.Resolve(ctx, area, addr("Altstadtmarkt", "7", "")); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.data["cederbaum_bs|page"]; !ok {
		t.Fatal("page not cached under the expected scope")
	}
	// Resolve, SearchStreets and Fetch all use the cached copy.
	if _, err := a.SearchStreets(ctx, area, "adolf"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Fetch(ctx, address("Altstadtmarkt")); err != nil {
		t.Fatal(err)
	}
	if n := site.requests(); n != 1 {
		t.Errorf("%d requests for three cached calls, want 1", n)
	}
	// The cached copy gives the same answers as the download.
	got, err := a.Fetch(ctx, address("Altstadtmarkt"))
	if err != nil || len(got) != 4 || !got[2].Shifted {
		t.Errorf("Fetch from cache: %+v %v", got, err)
	}

	// FetchAll never uses the cache, and refreshes it.
	if _, err := a.FetchAll(ctx); err != nil {
		t.Fatal(err)
	}
	if n := site.requests(); n != 2 {
		t.Errorf("FetchAll must always download: %d requests", n)
	}

	// After 25 hours the page is downloaded again ...
	now = now.Add(25 * time.Hour)
	if _, err := a.Resolve(ctx, area, addr("Altstadtmarkt", "7", "")); err != nil {
		t.Fatal(err)
	}
	if n := site.requests(); n != 3 {
		t.Errorf("expired cache must be refreshed: %d requests", n)
	}
	// ... but when the website is down, the old copy is still used for the wizard ...
	now = now.Add(25 * time.Hour)
	site.set(nil, 503)
	if got, err := a.Resolve(ctx, area, addr("Altstadtmarkt", "7", "")); err != nil || len(got) != 1 {
		t.Errorf("stale cache should save the request: %v %v", got, err)
	}
	// ... but never for FetchAll, which feeds the database.
	if _, err := a.FetchAll(ctx); err == nil {
		t.Error("FetchAll must fail when the website is down, not return old data")
	}
}

func TestFetchUnknownLabelFromCacheRedownloadsOnce(t *testing.T) {
	site := newSite(t, synthPage([]string{"Altweg"}, []string{"01.10.2026,29.10.2026,26.11.2026"}))
	a := site.adapter(newMemCache())
	ctx := context.Background()
	if _, err := a.Fetch(ctx, address("Altweg")); err != nil {
		t.Fatal(err)
	}
	// Cederbaum renames the street. The cache is fresh but does not know the new label.
	site.set(synthPage([]string{"Neuweg"}, []string{"02.10.2026,30.10.2026,27.11.2026"}), 0)
	got, err := a.Fetch(ctx, address("Neuweg"))
	if err != nil || len(got) != 3 || got[0].Day != "2026-10-02" {
		t.Errorf("%v %v", got, err)
	}
	if n := site.requests(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	// A label that exists nowhere costs one more download, not an endless loop.
	if _, err := a.Fetch(ctx, address("Gibtesnicht")); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("err %v", err)
	}
	if n := site.requests(); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
}

func TestConcurrentSetupsShareOneDownload(t *testing.T) {
	site := newSite(t, fixture(t))
	a := site.adapter(newMemCache())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.Resolve(context.Background(), area, addr("Altstadtmarkt", "7", "")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := site.requests(); n != 1 {
		t.Errorf("%d downloads for 8 parallel setups, want 1", n)
	}
}

func TestPolitenessUserAgentAndInterval(t *testing.T) {
	site := newSite(t, fixture(t))
	a := New(Options{BaseURL: site.srv.URL, MinInterval: 150 * time.Millisecond})
	for i := 0; i < 2; i++ {
		if _, err := a.FetchAll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if site.agents[0] != "Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)" {
		t.Errorf("User-Agent %q", site.agents[0])
	}
	if gap := site.times[1].Sub(site.times[0]); gap < 140*time.Millisecond {
		t.Errorf("requests only %v apart", gap)
	}
	if d := New(Options{}).minGap; d != time.Second {
		t.Errorf("default interval %v, want 1s", d)
	}
}

// Nothing the user typed may end up in a log line or in an error text.
func TestNoUserInputInLogsOrErrors(t *testing.T) {
	var buf bytes.Buffer
	oldSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	oldLog, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { slog.SetDefault(oldSlog); log.SetOutput(oldLog); log.SetFlags(oldFlags) }()

	const secret = "Geheimweg"
	site := newSite(t, fixture(t))
	a := site.adapter(newMemCache())
	ctx := context.Background()
	var errs []error
	_, e := a.Resolve(ctx, area, addr(secret, "13", "z"))
	errs = append(errs, e)
	_, e = a.SearchStreets(ctx, area, secret)
	errs = append(errs, e)
	_, e = a.Fetch(ctx, address(secret))
	errs = append(errs, e)
	_, _, e = a.NextStep(ctx, area, address(secret), nil)
	errs = append(errs, e)
	site.set(nil, 503)
	_, e = a.Fetch(ctx, address(secret+" 2"))
	errs = append(errs, e)
	b := New(Options{BaseURL: site.srv.URL, MinInterval: -1})
	_, e = b.Resolve(ctx, area, addr(secret, "13", "z"))
	errs = append(errs, e)

	for _, e := range errs {
		if e != nil && strings.Contains(e.Error(), secret) {
			t.Errorf("error text contains the user's input: %v", e)
		}
	}
	if strings.Contains(buf.String(), secret) || strings.Contains(buf.String(), "Altstadtmarkt") {
		t.Errorf("log output contains street names: %q", buf.String())
	}
}

func TestDisplayNameAndID(t *testing.T) {
	a := New(Options{})
	if a.ID() != "cederbaum_bs" || a.DisplayName("de") == "" || a.DisplayName("en") == a.DisplayName("de") {
		t.Errorf("%q %q %q", a.ID(), a.DisplayName("de"), a.DisplayName("en"))
	}
}

func TestShiftedDays(t *testing.T) {
	// Fridays, with Christmas moved to Thursday: only the Thursday is flagged.
	got := shiftedDays([]string{"2026-11-27", "2026-12-24", "2027-01-22", "2027-02-19"})
	if !reflect.DeepEqual(got, map[string]bool{"2026-12-24": true}) {
		t.Errorf("got %v", got)
	}
	// Two weekdays in equal parts: a pattern we do not understand, nothing is flagged.
	if got := shiftedDays([]string{"2026-10-06", "2026-10-08", "2026-10-20", "2026-10-22"}); len(got) != 0 {
		t.Errorf("irregular street flagged: %v", got)
	}
	// Too few dates to tell.
	if got := shiftedDays([]string{"2026-10-06", "2026-10-08"}); len(got) != 0 {
		t.Errorf("flagged %v", got)
	}
}

func TestParseDates(t *testing.T) {
	if got := parseDates("22.10.2026, 08.10.2026,08.10.2026,"); !reflect.DeepEqual(got, []string{"2026-10-08", "2026-10-22"}) {
		t.Errorf("got %v", got)
	}
	if got := parseDates("08.10.2026,31.02.2026"); got != nil {
		t.Errorf("one bad date must void the entry, got %v", got)
	}
	if got := parseDates(""); got != nil {
		t.Errorf("got %v", got)
	}
}
