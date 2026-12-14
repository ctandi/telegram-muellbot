//go:build live

package aha

import (
	"context"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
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
