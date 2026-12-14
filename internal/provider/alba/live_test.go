//go:build live

package alba

import (
	"context"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
)

// Run with: go test -tags live ./internal/provider/alba
// Talks to the real website. ALBA's robots.txt asks for "Crawl-delay: 240", so run
// this RARELY (not in a loop, not on every commit): one run sends 4 requests (2 in the wizard, 2 for the dates in December),
// one per second, which is more than the crawl delay allows over time. It uses the
// public address Altstadtmarkt 7, Braunschweig.
func TestLiveAltstadtmarkt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	// Obey robots.txt (Crawl-delay: 240) even here: the adapter waits 4 minutes between requests,
	// so this test takes up to about 20 minutes. That is why the CI runs it only once a week.
	a := New(Options{MinInterval: 240 * time.Second})
	area := coverage.Area{ID: "braunschweig", Name: "Braunschweig"}

	// "Altstadtmarkt" is spelled the same everywhere, so this takes ajaxlist + hnrlist.
	cands, err := a.Resolve(ctx, area, provider.NormalizedAddress{ZIP: "38100", Municipality: "Braunschweig", Street: "Altstadtmarkt", HouseNumber: "7"})
	if err != nil || len(cands) != 1 {
		t.Fatalf("Resolve: %d candidates, err %v", len(cands), err)
	}
	step, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil || step.Kind != provider.StepDone {
		t.Fatalf("NextStep: %+v, err %v", step, err)
	}
	if addr.Key != "alba_bs:altstadtmarkt|7" {
		t.Fatalf("unexpected key %q", addr.Key)
	}
	// In December this fetches two years (two more requests).
	pickups, err := a.Fetch(ctx, addr)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	today := time.Now().Format("2006-01-02")
	future := 0
	for _, p := range pickups {
		if p.Day >= today {
			future++
		}
	}
	if future == 0 {
		t.Fatalf("no pickup today or later among %d dates", len(pickups))
	}
	t.Logf("%d pickups, %d from today on, key %s", len(pickups), future, addr.Key)
}
