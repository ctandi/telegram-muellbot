package refresher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// bulkProv is a fake provider with one page for everybody, like Cederbaum.
type bulkProv struct {
	*fakeProv
	mu    sync.Mutex
	calls []time.Time
	fn    func(now time.Time) (map[string][]provider.Pickup, error)
}

func (b *bulkProv) FetchAll(ctx context.Context) (map[string][]provider.Pickup, error) {
	now := b.clk.Now()
	b.mu.Lock()
	b.calls = append(b.calls, now)
	b.mu.Unlock()
	return b.fn(now)
}
func (b *bulkProv) n() int { b.mu.Lock(); defer b.mu.Unlock(); return len(b.calls) }

func newBulkEnv(t *testing.T, start time.Time, fn func(now time.Time) (map[string][]provider.Pickup, error)) (*env, *bulkProv) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e := &env{t: t, ctx: ctx, s: s, loc: berlin(t), clk: &clock{t: start}, out: &syncBuf{}}
	e.p = &fakeProv{id: "cederbaum_bs", clk: e.clk, fn: func(string, time.Time) ([]provider.Pickup, error) {
		return nil, errors.New("single fetch must never be used for a bulk provider")
	}}
	bp := &bulkProv{fakeProv: e.p, fn: fn}
	e.r = New(Deps{
		Store: s, Providers: map[string]provider.Provider{"cederbaum_bs": bp},
		Log: slog.New(slog.NewTextHandler(e.out, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Loc: e.loc, Now: e.clk.Now, Rand: rand.New(rand.NewPCG(1, 2)), Sleep: e.clk.Sleep,
	})
	return e, bp
}

func bulkKeys(n int) []string {
	var keys []string
	for i := 0; i < n; i++ {
		keys = append(keys, fmt.Sprintf("cederbaum_bs:Musterweg %d", i))
	}
	return keys
}

// 200 followed addresses, but only ONE page request per day, and every address gets its dates.
func TestBulkOneRequestUpdatesEveryAddress(t *testing.T) {
	loc := berlin(t)
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, loc)
	keys := bulkKeys(200)
	e, bp := newBulkEnv(t, start, func(now time.Time) (map[string][]provider.Pickup, error) {
		m := map[string][]provider.Pickup{}
		for _, k := range keys {
			m[k] = weekly(now, now.AddDate(0, 0, 80), loc)
		}
		return m, nil
	})
	for _, k := range keys {
		e.seed(k, "cederbaum_bs", "2027-01-05", "bulk", nil, true)
	}
	e.run(3*24*time.Hour, 10*time.Minute)

	// Seeded schedules have no end far away, so the first page request happens at once;
	// afterwards it is one request per night, never one per address.
	if n := bp.n(); n < 2 || n > 4 {
		t.Fatalf("%d page requests in 3 days, want about one per day", n)
	}
	if e.p.count() != 0 {
		t.Errorf("%d single fetches for a bulk provider", e.p.count())
	}
	for _, k := range keys[:3] {
		d := e.info(k)
		if d.DataUntil < "2027-02-01" {
			t.Errorf("%s: dates end %s, the bulk fetch did not update them", k, d.DataUntil)
		}
		if d.Reason != ReasonBulk || d.NextRefreshAt != 0 {
			t.Errorf("%s: reason %q next %d, want bulk without an own fetch time", k, d.Reason, d.NextRefreshAt)
		}
	}
	// Later requests only happen inside the night window.
	for _, at := range bp.calls[1:] {
		if h := at.In(loc).Hour(); h < 1 || h >= 5 {
			t.Errorf("routine page request at %s, outside 01:00-05:00", at.In(loc).Format("15:04"))
		}
	}
}

// A street that vanished from the page only hurts its own schedule, not the whole provider.
func TestBulkMissingStreetDoesNotPauseTheProvider(t *testing.T) {
	loc := berlin(t)
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, loc)
	keys := bulkKeys(5)
	e, bp := newBulkEnv(t, start, func(now time.Time) (map[string][]provider.Pickup, error) {
		m := map[string][]provider.Pickup{}
		for _, k := range keys[1:] { // keys[0] is gone
			m[k] = weekly(now, now.AddDate(0, 0, 60), loc)
		}
		return m, nil
	})
	for _, k := range keys {
		e.seed(k, "cederbaum_bs", "2026-12-20", "bulk", nil, true)
	}
	e.run(2*time.Hour, 10*time.Minute)
	if bp.n() != 1 {
		t.Fatalf("%d page requests, want 1", bp.n())
	}
	if got := e.info(keys[0]); got.FailCount != 1 {
		t.Errorf("missing street: fail_count %d, want 1", got.FailCount)
	}
	if got := e.info(keys[1]); got.FailCount != 0 || got.DataUntil < "2027-01-15" {
		t.Errorf("other street not updated: %+v", got)
	}
	if st, _ := e.s.GetProviderState(e.ctx, "cederbaum_bs"); st.PausedUntil != 0 {
		t.Error("the provider was paused because of one missing street")
	}
}

// Three failed downloads in a row pause the provider for 6 hours; nothing is requested meanwhile.
func TestBulkFailuresPauseTheProvider(t *testing.T) {
	loc := berlin(t)
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, loc)
	e, bp := newBulkEnv(t, start, func(now time.Time) (map[string][]provider.Pickup, error) {
		return nil, errors.New("down")
	})
	e.seed("cederbaum_bs:Musterweg 1", "cederbaum_bs", "2026-12-20", "bulk", nil, true)
	e.run(36*time.Hour, 5*time.Minute)
	// 3 attempts (1 h and 4 h apart), then a 6 h pause, then it tries again: far fewer than
	// one request per tick.
	if n := bp.n(); n < 3 || n > 9 {
		t.Fatalf("%d page requests in 36 h of failures, want a handful", n)
	}
	st, _ := e.s.GetProviderState(e.ctx, "cederbaum_bs")
	if st.ConsecutiveFail == 0 && st.PausedUntil == 0 {
		t.Error("failures were not recorded")
	}
}

// Nobody follows an address: no request at all.
func TestBulkWithoutFollowersMakesNoRequest(t *testing.T) {
	loc := berlin(t)
	e, bp := newBulkEnv(t, time.Date(2026, 12, 14, 12, 0, 0, 0, loc), func(now time.Time) (map[string][]provider.Pickup, error) {
		return nil, errors.New("must not be called")
	})
	e.seed("cederbaum_bs:Alt 1", "cederbaum_bs", "2026-12-20", "bulk", nil, false)
	e.run(48*time.Hour, 10*time.Minute)
	if bp.n() != 0 {
		t.Errorf("%d page requests although nobody follows an address", bp.n())
	}
}

// A schedule the bot just stored gets no own fetch time from the planner.
func TestReplanGivesBulkSchedulesNoOwnTime(t *testing.T) {
	loc := berlin(t)
	e, _ := newBulkEnv(t, time.Date(2026, 12, 14, 12, 0, 0, 0, loc), func(now time.Time) (map[string][]provider.Pickup, error) {
		return nil, errors.New("unused")
	})
	soon := e.clk.Now().Add(30 * 24 * time.Hour)
	e.seed("cederbaum_bs:Neu 1", "cederbaum_bs", "2027-01-20", "verify", &soon, true)
	if err := e.r.Replan(e.ctx, "cederbaum_bs:Neu 1"); err != nil {
		t.Fatal(err)
	}
	d := e.info("cederbaum_bs:Neu 1")
	if d.Reason != ReasonBulk || d.NextRefreshAt != 0 {
		t.Errorf("after Replan: %+v, want reason bulk and no own time", d)
	}
}
