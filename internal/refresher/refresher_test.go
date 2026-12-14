package refresher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// ---- test tools: fake clock, fake provider, simulation helpers --------------------------

// clock is a fake clock. Nothing in these tests waits for real time or touches the network.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// Sleep is what the refresher calls to keep its pacing: here it just moves the clock on.
func (c *clock) Sleep(ctx context.Context, d time.Duration) error { c.Advance(d); return ctx.Err() }

type call struct {
	key string
	at  time.Time
}

// fakeProv is a provider whose answers come from a function.
type fakeProv struct {
	id  string
	clk *clock
	mu  sync.Mutex
	log []call
	fn  func(key string, now time.Time) ([]provider.Pickup, error)
}

func (f *fakeProv) ID() string                     { return f.id }
func (f *fakeProv) DisplayName(lang string) string { return f.id }
func (f *fakeProv) SearchStreets(context.Context, coverage.Area, string) ([]string, error) {
	return nil, nil
}
func (f *fakeProv) Resolve(context.Context, coverage.Area, provider.NormalizedAddress) ([]provider.Address, error) {
	return nil, nil
}
func (f *fakeProv) NextStep(context.Context, coverage.Area, provider.Address, []provider.Answer) (provider.Step, provider.Address, error) {
	return provider.Step{}, provider.Address{}, nil
}
func (f *fakeProv) Fetch(ctx context.Context, a provider.Address) ([]provider.Pickup, error) {
	now := f.clk.Now()
	f.mu.Lock()
	f.log = append(f.log, call{a.Key, now})
	f.mu.Unlock()
	return f.fn(a.Key, now)
}
func (f *fakeProv) calls() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.log...)
}
func (f *fakeProv) count() int { return len(f.calls()) }

// weekly returns residual pickups every 7 days from today until `until` (inclusive).
func weekly(now time.Time, until time.Time, loc *time.Location) []provider.Pickup {
	var out []provider.Pickup
	d := now.In(loc)
	for t := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, loc); !t.After(until); t = t.AddDate(0, 0, 7) {
		out = append(out, provider.Pickup{Day: t.Format("2006-01-02"), Type: waste.Residual, RawLabel: "Restabfall"})
	}
	return out
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	t   *testing.T
	ctx context.Context
	s   *store.Store
	clk *clock
	p   *fakeProv
	r   *Refresher
	loc *time.Location
	out *syncBuf
}

func newEnv(t *testing.T, providerID string, start time.Time, cfg Config, fn func(key string, now time.Time) ([]provider.Pickup, error)) *env {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	e := &env{t: t, ctx: ctx, s: s, loc: berlin(t), clk: &clock{t: start}, out: &syncBuf{}}
	e.p = &fakeProv{id: providerID, clk: e.clk, fn: fn}
	e.r = New(Deps{
		Store: s, Providers: map[string]provider.Provider{providerID: e.p},
		Log: slog.New(slog.NewTextHandler(e.out, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Loc: e.loc, Now: e.clk.Now, Rand: rand.New(rand.NewPCG(42, 7)), Sleep: e.clk.Sleep, Config: cfg,
	})
	return e
}

// seed inserts a schedule exactly as the database would look after the bot stored it.
func (e *env) seed(key, prov, dataUntil, reason string, next *time.Time, followed bool) {
	e.t.Helper()
	var n, unused any
	if next != nil {
		n = next.Unix()
	}
	if !followed {
		unused = e.clk.Now().Unix()
	}
	_, err := e.s.W.Exec(`INSERT INTO addresses (address_key, provider, params_json, city, data_until, last_fetch_ok_at,
		fail_count, next_refresh_at, refresh_reason, unused_since) VALUES (?, ?, '{}', 'X', ?, ?, 0, ?, ?, ?)`,
		key, prov, dataUntil, e.clk.Now().Unix(), n, reason, unused)
	if err != nil {
		e.t.Fatal(err)
	}
}

// run advances the clock in steps and lets the refresher look at the world after each step.
func (e *env) run(total, step time.Duration) {
	for elapsed := time.Duration(0); elapsed < total; elapsed += step {
		e.clk.Advance(step)
		e.r.Tick(e.ctx)
	}
}

func (e *env) day(t time.Time) string { return t.In(e.loc).Format("2006-01-02") }

func (e *env) stat(day, key string) int {
	n, err := e.s.Stat(e.ctx, day, key)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) info(key string) store.DueAddress {
	d, ok, err := e.s.GetAddressInfo(e.ctx, key)
	if err != nil || !ok {
		e.t.Fatalf("info %s: %v %v", key, ok, err)
	}
	return d
}

// firstCalls returns the time of the first fetch per key.
func firstCalls(cs []call) map[string]time.Time {
	m := map[string]time.Time{}
	for _, c := range cs {
		if _, ok := m[c.key]; !ok {
			m[c.key] = c.at
		}
	}
	return m
}

// ---- (a) 100 Hamburg-like schedules whose dates end in 14 days ---------------------------

func TestSpreadRollingProvider(t *testing.T) {
	start := local(t, "2030-01-10 12:00")
	loc := berlin(t)
	e := newEnv(t, "srh", start, Config{}, nil)
	// The provider rolls ahead: every fetch brings dates for the next 120 days.
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		return weekly(now, now.AddDate(0, 0, 120), loc), nil
	}
	const n = 100
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("srh:%03d", i)
		// What SavePickups leaves behind: "verify in 28-42 days", which is AFTER the dates end.
		next := start.AddDate(0, 0, 35)
		e.seed(key, "srh", "2030-01-24", "verify", &next, true)
		if err := e.r.Replan(e.ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	e.run(16*24*time.Hour, 10*time.Minute)

	first := firstCalls(e.p.calls())
	if len(first) != n {
		t.Fatalf("%d of %d schedules were fetched", len(first), n)
	}
	perDay := map[string]int{}
	runsOutMinus3 := local(t, "2030-01-21 00:00") // the dates end on Jan 24 (end of day)
	for key, at := range first {
		perDay[e.day(at)]++
		if at.After(runsOutMinus3) {
			t.Errorf("%s fetched at %v, less than 3 days before the dates run out", key, at)
		}
		if !e.r.plan.InNightWindow(at) {
			t.Errorf("%s fetched at %v: not in the night window", key, at)
		}
	}
	t.Logf("first fetches per day: %v", perDay)
	if len(perDay) < 5 {
		t.Errorf("fetches only on %d days: %v", len(perDay), perDay)
	}
	for d, c := range perDay {
		if c > n/4 {
			t.Errorf("day %s has %d of %d fetches (more than 25%%)", d, c, n)
		}
	}
	// Each schedule was fetched once, and now has the 120 days and a routine check ahead.
	if e.p.count() != n {
		t.Errorf("%d fetches for %d schedules", e.p.count(), n)
	}
	if in := e.info("srh:000"); in.Reason != ReasonVerify || in.DataUntil < "2030-05-01" {
		t.Errorf("after fetch: %+v", in)
	}
}

// ---- (b) 500 waiting aha schedules: no fetch until the probe sees news --------------------

func TestWaitingAddressesAndProbe(t *testing.T) {
	start := local(t, "2030-01-10 12:00")
	loc := berlin(t)
	var mu sync.Mutex
	publishedEnd := local(t, "2030-03-01 00:00")
	e := newEnv(t, "aha", start, Config{}, nil)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		mu.Lock()
		defer mu.Unlock()
		return weekly(now, publishedEnd, loc), nil
	}
	const n = 500
	du := map[string]string{}
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("aha:%03d", i)
		d := time.Date(2030, 2, 20+i/50, 0, 0, 0, 0, time.UTC).Format("2006-01-02") // Feb 20 - Mar 1
		du[key] = d
		e.seed(key, "aha", d, "wait", nil, true)
	}
	// The probe: the schedule most chats follow.
	e.seed("aha:probe", "aha", "2030-03-01", "wait", nil, true)
	for chat := int64(1); chat <= 2; chat++ {
		if _, err := e.s.UpsertChat(e.ctx, chat, "private", "de", "Europe/Berlin"); err != nil {
			t.Fatal(err)
		}
		if err := e.s.SaveSetup(e.ctx, store.SetupResult{ChatID: chat, TypesMask: 255,
			Sources: []store.SourceRow{{AddressKey: "aha:probe", TypesMask: 255}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.s.W.Exec("INSERT INTO provider_state (provider, published_until, last_probe_at, consecutive_fails) VALUES ('aha', '2030-03-01', ?, 0)", start.Unix()); err != nil {
		t.Fatal(err)
	}

	// Two weeks of nothing new: only the probe may be asked, never the 500.
	e.run(15*24*time.Hour, 10*time.Minute)
	probeCalls := 0
	for _, c := range e.p.calls() {
		if c.key != "aha:probe" {
			t.Fatalf("a waiting schedule was fetched at %v although nothing new is published", c.at)
		}
		probeCalls++
		if !e.r.plan.InNightWindow(c.at) {
			t.Errorf("probe at %v outside the night window", c.at)
		}
	}
	if probeCalls < 2 || probeCalls > 6 {
		t.Errorf("%d probes in 15 days, expected one every 3-5 days", probeCalls)
	}

	// The provider publishes the next block. The next probe sees it.
	mu.Lock()
	publishedEnd = local(t, "2030-08-31 00:00")
	mu.Unlock()
	published := e.clk.Now()
	before := e.p.count()
	e.run(14*24*time.Hour, 10*time.Minute)

	var seen []call
	for _, c := range e.p.calls()[before:] {
		if c.key != "aha:probe" {
			seen = append(seen, c)
		}
	}
	first := firstCalls(seen)
	if len(first) != n {
		t.Fatalf("%d of %d waiting schedules were fetched after the release", len(first), n)
	}
	if len(seen) != n {
		t.Errorf("%d fetches for %d schedules (each should be fetched once)", len(seen), n)
	}
	type fc struct {
		key string
		at  time.Time
	}
	var order []fc
	perDay := map[string]int{}
	for k, at := range first {
		order = append(order, fc{k, at})
		perDay[e.day(at)]++
	}
	sort.Slice(order, func(i, j int) bool { return order[i].at.Before(order[j].at) })
	span := order[len(order)-1].at.Sub(order[0].at).Hours() / 24
	t.Logf("%d probes before the news; release spread %.1f days over %d days: %v", probeCalls, span, len(perDay), perDay)
	if span < 4 || span > 10.5 {
		t.Errorf("released schedules spread over %.1f days, want 5-10", span)
	}
	if len(perDay) < 5 {
		t.Errorf("fetches on only %d days", len(perDay))
	}
	if d := order[len(order)-1].at.Sub(published).Hours() / 24; d > 16 { // probe delay (<= 5 days) + spread (<= 10)
		t.Errorf("last fetch %.1f days after the publication", d)
	}
	// Most urgent first: the end of the dates never goes down along the fetch order.
	for i := 1; i < len(order); i++ {
		if du[order[i].key] < du[order[i-1].key] {
			t.Fatalf("schedule ending %s was fetched after one ending %s", du[order[i-1].key], du[order[i].key])
		}
	}
	// And they have new dates and go back to routine checks.
	if in := e.info("aha:000"); in.Reason != ReasonVerify || in.DataUntil != "2030-08-28" && in.DataUntil < "2030-08-01" {
		t.Errorf("after release: %+v", in)
	}
}

// A restart must not strand schedules in 'wait' when the provider has already published.
func TestStartupReleasesWaiting(t *testing.T) {
	start := local(t, "2030-01-10 02:00")
	e := newEnv(t, "aha", start, Config{}, func(key string, now time.Time) ([]provider.Pickup, error) {
		return weekly(now, now.AddDate(0, 6, 0), berlin(t)), nil
	})
	e.seed("aha:a", "aha", "2030-02-01", "wait", nil, true)
	if _, err := e.s.W.Exec("INSERT INTO provider_state (provider, published_until, last_probe_at) VALUES ('aha', '2030-12-31', ?)", start.Unix()); err != nil {
		t.Fatal(err)
	}
	e.r.Tick(e.ctx)
	in := e.info("aha:a")
	if in.Reason != ReasonHorizon || in.NextRefreshAt == 0 {
		t.Fatalf("schedule still waiting: %+v", in)
	}
}

// ---- (c) circuit breaker ----------------------------------------------------------------

func TestCircuitBreaker(t *testing.T) {
	start := local(t, "2030-01-11 02:00")
	boom := errors.New("boom")
	fail := true
	var mu sync.Mutex
	e := newEnv(t, "srh", start, Config{}, nil)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return nil, boom
		}
		return weekly(now, now.AddDate(0, 4, 0), berlin(t)), nil
	}
	due := start.Add(-time.Minute)
	for i := 0; i < 6; i++ {
		e.seed(fmt.Sprintf("srh:%d", i), "srh", "2030-03-01", "retry", &due, true)
	}
	e.r.Tick(e.ctx)
	if e.p.count() != 3 {
		t.Fatalf("%d fetches, want 3: the breaker must stop the provider after 3 different failures", e.p.count())
	}
	st, _ := e.s.GetProviderState(e.ctx, "srh")
	wantUntil := e.clk.Now().Add(6 * time.Hour).Unix()
	if st.PausedUntil < wantUntil-60 || st.PausedUntil > wantUntil {
		t.Fatalf("paused_until = %d, want about now + 6 h (%d)", st.PausedUntil, wantUntil)
	}
	// Paused for 6 h: nothing happens, not even retries.
	e.run(5*time.Hour+50*time.Minute, 10*time.Minute)
	if e.p.count() != 3 {
		t.Fatalf("%d fetches while paused", e.p.count())
	}
	// Pause over; the provider works again, so the queue is processed and the failures are forgotten.
	mu.Lock()
	fail = false
	mu.Unlock()
	e.run(30*time.Minute, 10*time.Minute)
	if e.p.count() <= 3 {
		t.Fatal("fetching did not resume after the pause")
	}
	st, _ = e.s.GetProviderState(e.ctx, "srh")
	if st.ConsecutiveFail != 0 {
		t.Errorf("a success must reset the failure count, is %d", st.ConsecutiveFail)
	}
	if e.stat(e.day(e.clk.Now()), "fetch_fail_srh") != 3 {
		t.Errorf("fetch_fail_srh = %d", e.stat(e.day(e.clk.Now()), "fetch_fail_srh"))
	}
	if !strings.Contains(e.out.String(), "provider paused") {
		t.Error("the pause must be logged")
	}
}

func TestBreakerNeedsDifferentAddresses(t *testing.T) {
	start := local(t, "2030-01-11 02:00")
	e := newEnv(t, "srh", start, Config{}, func(string, time.Time) ([]provider.Pickup, error) { return nil, errors.New("boom") })
	due := start.Add(-time.Minute)
	e.seed("srh:only", "srh", "2030-03-01", "verify", &due, true)
	e.run(4*24*time.Hour, time.Minute)
	if e.p.count() < 5 {
		t.Fatalf("only %d attempts: one broken schedule must not stop the provider", e.p.count())
	}
	if st, _ := e.s.GetProviderState(e.ctx, "srh"); st.PausedUntil != 0 {
		t.Fatal("one schedule failing repeatedly must not trip the breaker")
	}
}

func TestBreakerResetByOneSuccess(t *testing.T) {
	start := local(t, "2030-01-11 02:00")
	n := 0
	e := newEnv(t, "srh", start, Config{}, nil)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		n++
		if n == 3 { // fail, fail, success, fail, fail
			return weekly(now, now.AddDate(0, 4, 0), berlin(t)), nil
		}
		return nil, errors.New("boom")
	}
	due := start.Add(-time.Minute)
	for i := 0; i < 5; i++ {
		e.seed(fmt.Sprintf("srh:%d", i), "srh", "2030-03-01", "retry", &due, true)
	}
	e.r.Tick(e.ctx)
	if e.p.count() != 5 {
		t.Fatalf("%d fetches, want 5 (a success in between resets the count)", e.p.count())
	}
}

// ---- (d) daily budget ------------------------------------------------------------------

func TestDailyBudgetMovesLeftoversToNextNight(t *testing.T) {
	start := local(t, "2030-01-11 01:30")
	loc := berlin(t)
	e := newEnv(t, "srh", start, Config{DailyBudget: 10, Pacing: map[string]time.Duration{"srh": time.Second}},
		func(key string, now time.Time) ([]provider.Pickup, error) {
			return weekly(now, now.AddDate(0, 4, 0), loc), nil
		})
	due := start.Add(-time.Hour)
	// Scrambled insert order: the queue must follow the end of the dates, not the insert order.
	for _, i := range rand.New(rand.NewPCG(1, 1)).Perm(25) {
		e.seed(fmt.Sprintf("srh:%02d", i), "srh", fmt.Sprintf("2030-03-%02d", i+1), "verify", &due, true)
	}
	e.run(3*24*time.Hour, 10*time.Minute)

	cs := e.p.calls()
	if len(cs) != 25 {
		t.Fatalf("%d fetches in 3 days, want 25", len(cs))
	}
	perDay := map[string]int{}
	for _, c := range cs {
		perDay[e.day(c.at)]++
	}
	if perDay["2030-01-11"] != 10 || perDay["2030-01-12"] != 10 || perDay["2030-01-13"] != 5 {
		t.Fatalf("fetches per day = %v, want 10 / 10 / 5", perDay)
	}
	// Urgency first: night 1 got the 10 whose dates end first, and so on.
	for i, c := range cs {
		if want := fmt.Sprintf("srh:%02d", i); c.key != want {
			t.Fatalf("fetch #%d was %s, want %s (most urgent first)", i, c.key, want)
		}
	}
	if got := e.stat("2030-01-11", "fetches_srh"); got != 10 {
		t.Errorf("fetches_srh counter = %d, want 10", got)
	}
}

// ---- (e) night window ------------------------------------------------------------------

func TestNightWindow(t *testing.T) {
	start := local(t, "2030-01-10 12:00") // midday
	loc := berlin(t)
	e := newEnv(t, "srh", start, Config{}, func(key string, now time.Time) ([]provider.Pickup, error) {
		return weekly(now, now.AddDate(0, 4, 0), loc), nil
	})
	due := start.Add(-time.Hour)
	e.seed("srh:routine", "srh", "2030-06-30", "verify", &due, true)
	e.seed("srh:urgent", "srh", "2030-01-11", "verify", &due, true)   // 1 day of dates left
	e.seed("srh:twodays", "srh", "2030-01-12", "horizon", &due, true) // exactly 2 days left
	e.seed("srh:retry", "srh", "2030-06-30", "retry", &due, true)
	e.seed("srh:later", "srh", "2030-06-30", "verify", &due, true)
	e.r.Tick(e.ctx)

	got := map[string]bool{}
	for _, c := range e.p.calls() {
		got[c.key] = true
	}
	if len(got) != 3 || !got["srh:urgent"] || !got["srh:twodays"] || !got["srh:retry"] {
		t.Fatalf("at midday only urgent and retry fetches may run, got %v", got)
	}
	// The routine ones run in the night, and only then.
	e.run(24*time.Hour, 10*time.Minute)
	for _, c := range e.p.calls() {
		if c.key == "srh:routine" || c.key == "srh:later" {
			if h := c.at.In(loc).Hour(); h < 1 || h > 4 {
				t.Errorf("routine fetch at %v: outside 01:00-05:00", c.at.In(loc))
			}
		}
	}
	if e.p.count() != 5 {
		t.Fatalf("%d fetches, want 5", e.p.count())
	}
}

// ---- (f) retry backoff ------------------------------------------------------------------

func TestRetryBackoffSchedule(t *testing.T) {
	start := local(t, "2030-01-11 02:00")
	e := newEnv(t, "srh", start, Config{}, func(string, time.Time) ([]provider.Pickup, error) { return nil, errors.New("boom") })
	due := start.Add(-time.Minute)
	e.seed("srh:a", "srh", "2030-03-01", "verify", &due, true)
	e.run(5*24*time.Hour, time.Minute)

	cs := e.p.calls()
	wantBase := []time.Duration{time.Hour, 4 * time.Hour, 12 * time.Hour, 24 * time.Hour, 24 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	if len(cs) < len(wantBase) {
		t.Fatalf("only %d attempts", len(cs))
	}
	for i, base := range wantBase {
		gap := cs[i+1].at.Sub(cs[i].at)
		lo, hi := time.Duration(float64(base)*0.8), time.Duration(float64(base)*1.2)+time.Minute
		if gap < lo || gap > hi {
			t.Errorf("gap after attempt %d = %v, want %v +-20%%", i+1, gap, base)
		}
	}
	in := e.info("srh:a")
	if in.Reason != "retry" || in.FailCount != len(cs) {
		t.Errorf("state = %+v after %d attempts", in, len(cs))
	}
	var errText string
	e.s.R.QueryRow("SELECT last_fetch_err FROM addresses WHERE address_key = 'srh:a'").Scan(&errText)
	if errText != "error" {
		t.Errorf("last_fetch_err = %q, want the class only", errText)
	}
}

// ---- (g) change detection -----------------------------------------------------------------

func TestChangeDetectionCountsScheduleChanged(t *testing.T) {
	start := local(t, "2030-01-10 12:00")
	loc := berlin(t)
	mode := 0
	e := newEnv(t, "srh", start, Config{}, nil)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		p := func(d string) provider.Pickup {
			return provider.Pickup{Day: d, Type: waste.Residual, RawLabel: "Restabfall"}
		}
		if mode == 0 { // the same dates as stored, plus further ahead
			return []provider.Pickup{p("2030-01-11"), p("2030-01-18"), p("2030-01-25"), p("2030-02-01")}, nil
		}
		// A holiday moved one pickup.
		return []provider.Pickup{p("2030-01-11"), p("2030-01-19"), p("2030-01-25"), p("2030-02-01")}, nil
	}
	_ = loc
	row := store.AddressRow{Key: "srh:a", Provider: "srh", ParamsJSON: "{}", City: "X"}
	stored := []store.PickupRow{{Day: "2030-01-11", TypeBit: 1, RawLabel: "Restabfall"}, {Day: "2030-01-18", TypeBit: 1, RawLabel: "Restabfall"}}
	if err := e.s.SavePickups(e.ctx, row, stored, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.W.Exec("UPDATE addresses SET unused_since = NULL"); err != nil {
		t.Fatal(err)
	}
	refetch := func() {
		if err := e.s.SetNextRefresh(e.ctx, "srh:a", store.FetchPlan{Reason: "retry", At: e.clk.Now().Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		e.r.Tick(e.ctx)
	}
	today := e.day(e.clk.Now())
	refetch()
	if e.p.count() != 1 || e.stat(today, "schedule_changed") != 0 {
		t.Fatalf("calls %d, schedule_changed %d: same dates are no change", e.p.count(), e.stat(today, "schedule_changed"))
	}
	mode = 1
	refetch()
	if e.p.count() != 2 || e.stat(today, "schedule_changed") != 1 {
		t.Fatalf("calls %d, schedule_changed %d: a moved pickup must be counted", e.p.count(), e.stat(today, "schedule_changed"))
	}
	refetch() // same as the last time again
	if e.stat(today, "schedule_changed") != 1 {
		t.Fatalf("schedule_changed = %d after an identical fetch", e.stat(today, "schedule_changed"))
	}
	if e.stat(today, "fetch_ok_srh") != 3 {
		t.Errorf("fetch_ok_srh = %d", e.stat(today, "fetch_ok_srh"))
	}
}

// ---- privacy, unknown labels, unused schedules ----------------------------------------------

func TestLogsHoldNoAddressesAndUnknownLabelsWarnOnce(t *testing.T) {
	start := local(t, "2030-01-10 12:00")
	mode := "label"
	e := newEnv(t, "srh", start, Config{}, nil)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		if mode == "fail" {
			return nil, fmt.Errorf("GET https://example.org/?strasse=Musterstra%%C3%%9Fe+5: %w", context.DeadlineExceeded)
		}
		return []provider.Pickup{{Day: "2030-02-01", Type: waste.Other, RawLabel: "Sperrmuell"},
			{Day: "2030-02-08", Type: waste.Other, RawLabel: "Sperrmuell"}}, nil
	}
	due := start.Add(-time.Minute)
	e.seed("srh:Musterstrasse|5", "srh", "2030-01-11", "retry", &due, true)
	e.seed("srh:unused", "srh", "2030-01-11", "retry", &due, false)
	e.r.Tick(e.ctx)
	for i := 0; i < 2; i++ { // the same label again in later fetches
		if err := e.s.SetNextRefresh(e.ctx, "srh:Musterstrasse|5", store.FetchPlan{Reason: "retry", At: e.clk.Now().Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		e.r.Tick(e.ctx)
	}
	mode = "fail"
	if err := e.s.SetNextRefresh(e.ctx, "srh:Musterstrasse|5", store.FetchPlan{Reason: "retry", At: e.clk.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	e.r.Tick(e.ctx)

	logs := e.out.String()
	if n := strings.Count(logs, "unknown waste label"); n != 1 {
		t.Errorf("unknown label warned %d times, want once:\n%s", n, logs)
	}
	if !strings.Contains(logs, "Sperrmuell") {
		t.Error("the raw label must be in the warning")
	}
	if !strings.Contains(logs, "class=timeout") {
		t.Errorf("failure must be logged with its class:\n%s", logs)
	}
	for _, bad := range []string{"Musterstra", "strasse", "example.org", "Musterstrasse"} {
		if strings.Contains(logs, bad) {
			t.Errorf("log contains %q:\n%s", bad, logs)
		}
	}
	for _, c := range e.p.calls() {
		if c.key == "srh:unused" {
			t.Error("an address nobody follows must not be fetched")
		}
	}
}

// A paused provider and an unknown waste label reach the owner as alerts (PLAN.md §8.4).
func TestAlertsForPausedProviderAndUnknownLabel(t *testing.T) {
	start := local(t, "2030-01-11 02:00")
	var alerts []string
	e := newEnv(t, "srh", start, Config{}, nil)
	e.r.d.Alert = func(text string) { alerts = append(alerts, text) }
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		if key == "srh:odd" {
			return []provider.Pickup{{Day: now.AddDate(0, 0, 3).Format("2006-01-02"), Type: waste.Other, RawLabel: "Grünschnitt"}}, nil
		}
		return nil, errors.New("boom")
	}
	due := start.Add(-time.Minute)
	e.seed("srh:odd", "srh", "2030-03-01", "retry", &due, true)
	e.r.Tick(e.ctx)
	if len(alerts) != 1 || !strings.Contains(alerts[0], "Grünschnitt") || !strings.Contains(alerts[0], "Stadtreinigung Hamburg") {
		t.Fatalf("alerts after the unknown label = %q", alerts)
	}
	for i := 0; i < 4; i++ {
		e.seed(fmt.Sprintf("srh:%d", i), "srh", "2030-03-01", "retry", &due, true)
	}
	e.r.Tick(e.ctx)
	if len(alerts) != 2 || !strings.Contains(alerts[1], "pausiere") || strings.Contains(alerts[1], "srh:") {
		t.Fatalf("alerts after three failures = %q", alerts)
	}
	// The same unknown label is announced only once per process.
	e.seed("srh:odd2", "srh", "2030-03-01", "retry", &due, true)
	e.p.fn = func(key string, now time.Time) ([]provider.Pickup, error) {
		return []provider.Pickup{{Day: now.AddDate(0, 0, 3).Format("2006-01-02"), Type: waste.Other, RawLabel: "Grünschnitt"}}, nil
	}
	e.run(7*time.Hour, 10*time.Minute)
	for _, a := range alerts {
		if strings.Count(a, "Grünschnitt") > 0 && a != alerts[0] {
			t.Errorf("the unknown label was announced twice: %q", alerts)
		}
	}
}
