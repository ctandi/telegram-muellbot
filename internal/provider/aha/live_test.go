//go:build live

package aha

import (
	"context"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Run with: go test -tags live ./internal/provider/aha
// Talks to the real website (about 4 requests, one per second), so it is not part
// of the normal test run. It uses the public address Opernplatz 1, Hannover.
func TestLiveOpernplatz(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a := New(Options{})
	area := coverage.Area{ID: "hannover", Name: "Hannover", ProviderParams: map[string]string{"gemeinde": "Hannover"}}

	cands, err := a.Resolve(ctx, area, provider.NormalizedAddress{ZIP: "30159", Municipality: "Hannover", Street: "Opernplatz", HouseNumber: "1"})
	if err != nil || len(cands) != 1 {
		t.Fatalf("Resolve: %d candidates, err %v", len(cands), err)
	}
	step, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil {
		t.Fatalf("NextStep: %v", err)
	}
	if step.Kind != provider.StepDone {
		t.Fatalf("NextStep asked a question: %+v", step)
	}
	if addr.Key == "" {
		t.Fatal("empty key")
	}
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

// The coverage check of PLAN.md §3.8: outside Hannover city, Remondis empties the yellow bin,
// but aha's calendar still lists those dates ("Leichtverpackungen"). The bot's coverage registry
// relies on that. If this test fails, aha stopped delivering them and the registry (and the
// status page's coverage check) must be revisited.
// Public address: the town hall of Garbsen.
func TestLiveUmlandStillDeliversYellowBinDates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a := New(Options{})
	area := coverage.Area{ID: "region-hannover-garbsen", Name: "Garbsen", ProviderParams: map[string]string{"gemeinde": "Garbsen"}}

	cands, err := a.Resolve(ctx, area, provider.NormalizedAddress{ZIP: "30823", Municipality: "Garbsen", Street: "Rathausplatz", HouseNumber: "1"})
	if err != nil || len(cands) != 1 {
		t.Fatalf("Resolve: %d candidates, err %v", len(cands), err)
	}
	_, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil {
		t.Fatalf("NextStep: %v", err)
	}
	pickups, err := a.Fetch(ctx, addr)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	for _, p := range pickups {
		if p.Type == waste.Packaging {
			return
		}
	}
	t.Fatalf("aha no longer lists yellow-bin dates for Garbsen (%d dates); PLAN.md §3.8 needs a decision", len(pickups))
}
