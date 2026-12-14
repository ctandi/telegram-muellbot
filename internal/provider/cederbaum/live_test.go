//go:build live

package cederbaum

import (
	"context"
	"testing"
	"time"
)

// Run with: go test -tags live ./internal/provider/cederbaum
// Talks to the real website with exactly ONE request (the page holds everything);
// the follow-up checks are served from the cache that FetchAll fills. It is not
// part of the normal test run. It uses only the public address Altstadtmarkt 7.
func TestLiveFetchAll(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	a := New(Options{Cache: newMemCache()})

	all, err := a.FetchAll(ctx)
	if err != nil {
		t.Fatalf("FetchAll: %v", err)
	}
	if len(all) < 1000 {
		t.Fatalf("only %d addresses, expected more than 1000 (the page had 1,820 options on 2026-12-14)", len(all))
	}
	var last string
	for key, ps := range all {
		if len(ps) == 0 {
			t.Fatalf("%q has no pickups", key)
		}
		for _, p := range ps {
			if _, err := time.Parse("2006-01-02", p.Day); err != nil {
				t.Fatalf("%q: bad date %q", key, p.Day)
			}
			if p.Day > last {
				last = p.Day
			}
		}
	}
	t.Logf("%d addresses, last date on the page: %s", len(all), last)

	cands, err := a.Resolve(ctx, area, addr("Altstadtmarkt", "7", ""))
	if err != nil || len(cands) != 1 {
		t.Fatalf("Resolve: %d candidates, err %v", len(cands), err)
	}
	if _, ok := all[cands[0].Key]; !ok {
		t.Fatalf("key %q from Resolve is not in FetchAll", cands[0].Key)
	}
	if _, err := a.Fetch(ctx, cands[0]); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
}
