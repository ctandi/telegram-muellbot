//go:build live

package srh

import (
	"context"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
)

// Run with: go test -tags live ./internal/provider/srh
// Talks to the real website (about 3 requests, one per second), so it is not part of the
// normal test run. It uses the public address Rathausmarkt 5, Hamburg (the Rathaus itself,
// number 1, is not in SRH's list) and checks that Rathausmarkt 1 gives the street's list.
func TestLiveRathausmarkt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	a := New(Options{})
	area := coverage.Area{ID: "hamburg", Name: "Hamburg"}

	cands, err := a.Resolve(ctx, area, provider.NormalizedAddress{ZIP: "20095", Municipality: "Hamburg", Street: "Rathausmarkt", HouseNumber: "5"})
	if err != nil || len(cands) != 1 {
		t.Fatalf("Resolve: %d candidates, err %v", len(cands), err)
	}
	step, addr, err := a.NextStep(ctx, area, cands[0], nil)
	if err != nil || step.Kind != provider.StepDone {
		t.Fatalf("NextStep: %+v, %v", step, err)
	}
	if addr.Key == "" || addr.Params["hnId"] == "" {
		t.Fatalf("incomplete address %+v", addr)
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
