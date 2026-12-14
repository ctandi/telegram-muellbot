// Command aha-fixtures re-records the test fixtures of the aha adapter from the
// live website: internal/provider/aha/testdata/. Run it with "make fixtures".
//
// It does the same calls the bot does (Resolve, NextStep, Fetch) for a few PUBLIC
// addresses and saves every answer of the website. About ten requests, at most
// one per second. Review the diff afterwards: when the website changed its layout,
// the tests in internal/provider/aha will fail on the new files, which is exactly
// what this is for.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/provider/aha"
)

// recorder is an http.RoundTripper that saves every answer to a file. The name
// of the file comes from "prefix", which main sets before each step.
type recorder struct {
	dir    string
	prefix string
	next   http.RoundTripper
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var form url.Values
	if req.Body != nil && req.GetBody != nil {
		b, _ := req.GetBody()
		raw, _ := io.ReadAll(b)
		form, _ = url.ParseQuery(string(raw))
	}
	resp, err := r.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}

	var name string
	switch {
	case req.Method == http.MethodGet:
		q := req.URL.Query()
		name = fmt.Sprintf("%s_%s_letter.html", strings.ToLower(q.Get("gemeinde")), q.Get("von"))
	case form.Get("ical") != "":
		name = r.prefix + "_ical.ics"
	case form.Get("ladeort") != "":
		name = r.prefix + "_table.html"
	default:
		name = r.prefix + "_search.html"
	}
	out := body
	if strings.HasSuffix(name, ".html") {
		out = trimPage(body)
	}
	if err := os.WriteFile(filepath.Join(r.dir, name), out, 0o644); err != nil {
		return nil, err
	}
	fmt.Println("recorded", name, len(out), "bytes")
	return resp, nil
}

// trimPage keeps only the calendar part of the page (about 30 KB instead of 300 KB:
// the menu, footer, contact form and embedded pictures are of no use to the tests).
// The kept HTML is byte for byte what the website sent.
func trimPage(b []byte) []byte {
	start := bytes.Index(b, []byte(`<div id="kalendertarget">`))
	end := bytes.Index(b, []byte(`<!-- TYPO3SEARCH_end -->`))
	if start < 0 || end < start {
		return b // layout changed: keep everything so it can be looked at
	}
	return b[start:end]
}

// memCache keeps street lists for this one run so each letter page is fetched once.
type memCache struct {
	mu sync.Mutex
	m  map[string][2]string
}

func (c *memCache) GetStreetCache(_ context.Context, p, scope string) (string, int64, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[p+scope]
	if !ok {
		return "", 0, false, nil
	}
	return v[0], time.Now().Unix(), true, nil
}

func (c *memCache) PutStreetCache(_ context.Context, p, scope, data string, _ int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[p+scope] = [2]string{data, ""}
	return nil
}

func main() {
	dir := flag.String("dir", "internal/provider/aha/testdata", "where to write the fixtures")
	flag.Parse()
	if err := run(*dir); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	rec := &recorder{dir: dir, next: http.DefaultTransport}
	a := aha.New(aha.Options{
		HTTPClient: &http.Client{Transport: rec, Timeout: 30 * time.Second},
		Cache:      &memCache{m: map[string][2]string{}},
	})
	ctx := context.Background()

	hannover := coverage.Area{ID: "hannover", Name: "Hannover", ProviderParams: map[string]string{"gemeinde": "Hannover"}}
	garbsen := coverage.Area{ID: "region-hannover-garbsen", Name: "Garbsen", ProviderParams: map[string]string{"gemeinde": "Garbsen"}}

	// 1. Opernplatz 1 (Staatsoper Hannover, a public building). The Neues Rathaus,
	//    Trammplatz 2, is not in aha's street list at all (step 3 shows that).
	if err := oneAddress(ctx, a, rec, "hannover_opernplatz_1", hannover,
		provider.NormalizedAddress{ZIP: "30159", Municipality: "Hannover", Street: "Opernplatz", HouseNumber: "1"}, true); err != nil {
		return err
	}
	// 2. A street name that exists in two districts: no further request (letter O is cached).
	if _, err := a.Resolve(ctx, hannover, provider.NormalizedAddress{Municipality: "Hannover", Street: "Oderstraße", HouseNumber: "5"}); err != nil {
		return err
	}
	// 3. The Rathaus is not in the list: records the letter page T for the "not found" test.
	if _, err := a.Resolve(ctx, hannover, provider.NormalizedAddress{Municipality: "Hannover", Street: "Trammplatz", HouseNumber: "2"}); err != nil {
		return err
	}
	// 4. A house number that does not exist: the website answers without a collection point.
	if err := oneAddress(ctx, a, rec, "hannover_opernplatz_99", hannover,
		provider.NormalizedAddress{Municipality: "Hannover", Street: "Opernplatz", HouseNumber: "99"}, false); err != nil {
		return err
	}
	// 5. Rathaus Garbsen (Umland: carries the REMONDIS note for Leichtverpackungen).
	return oneAddress(ctx, a, rec, "garbsen_rathausplatz_1", garbsen,
		provider.NormalizedAddress{ZIP: "30823", Municipality: "Garbsen", Street: "Rathausplatz", HouseNumber: "1"}, true)
}

func oneAddress(ctx context.Context, a *aha.Adapter, rec *recorder, prefix string, area coverage.Area, n provider.NormalizedAddress, fetch bool) error {
	rec.prefix = prefix
	cands, err := a.Resolve(ctx, area, n)
	if err != nil {
		return err
	}
	if len(cands) != 1 {
		return fmt.Errorf("%s: expected exactly one candidate, got %d", prefix, len(cands))
	}
	step, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if !fetch {
		if !errors.Is(err, provider.ErrNotFound) {
			return fmt.Errorf("%s: expected ErrNotFound, got %v", prefix, err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if step.Kind != provider.StepDone {
		return fmt.Errorf("%s: unexpected extra question; extend this tool", prefix)
	}
	pickups, err := a.Fetch(ctx, addr)
	if err != nil {
		return err
	}
	fmt.Printf("%s: key %s, %d pickups\n", prefix, addr.Key, len(pickups))
	return nil
}
