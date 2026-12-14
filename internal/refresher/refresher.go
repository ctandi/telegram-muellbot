package refresher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Config holds the tunable limits. A zero value (or missing map entry) means "use the
// default from PLAN.md §3.5".
type Config struct {
	Tick         time.Duration            // how often each provider is looked at (30 s)
	FetchTimeout time.Duration            // one provider call (60 s)
	DailyBudget  int                      // fetches per provider per day (300)
	Budgets      map[string]int           // per-provider override of DailyBudget
	Pacing       map[string]time.Duration // minimum gap between background fetches of one provider
	// BlockProviders publish new dates for everybody at once and use the probe and 'wait'
	// (aha, alba_bs). Everything else is treated as rolling (srh). nil = the default set.
	BlockProviders map[string]bool
	BreakerFails   int           // different schedules failing in a row that pause a provider (3)
	BreakerPause   time.Duration // how long (6 h)
	MinNewData     int           // see Planner.MinNewData (21 days)
	DueBatch       int           // how many due schedules are looked at per pass (500)
}

// DefaultPacing is the background limit per provider (PLAN.md §3.5). The aha adapter has
// its own 1 request/s limit for interactive use; this one is slower on purpose.
var DefaultPacing = map[string]time.Duration{
	"aha":     5 * time.Second,
	"srh":     5 * time.Second,
	"alba_bs": 240 * time.Second, // robots.txt Crawl-delay: 240
}

func (c Config) withDefaults() Config {
	if c.Tick <= 0 {
		c.Tick = 30 * time.Second
	}
	if c.FetchTimeout <= 0 {
		c.FetchTimeout = 60 * time.Second
	}
	if c.DailyBudget <= 0 {
		c.DailyBudget = 300
	}
	if c.BlockProviders == nil {
		c.BlockProviders = map[string]bool{"aha": true, "alba_bs": true}
	}
	if c.BreakerFails <= 0 {
		c.BreakerFails = 3
	}
	if c.BreakerPause <= 0 {
		c.BreakerPause = 6 * time.Hour
	}
	if c.DueBatch <= 0 {
		c.DueBatch = 500
	}
	return c
}

func (c Config) pacing(id string) time.Duration {
	if d, ok := c.Pacing[id]; ok {
		return d
	}
	if d, ok := DefaultPacing[id]; ok {
		return d
	}
	return 5 * time.Second
}

func (c Config) budget(id string) int {
	if b, ok := c.Budgets[id]; ok && b > 0 {
		return b
	}
	return c.DailyBudget
}

// Deps is everything the refresher needs from outside.
type Deps struct {
	Store     *store.Store
	Providers map[string]provider.Provider // keyed by provider ID, as in addresses.provider
	Log       *slog.Logger
	Loc       *time.Location // DEFAULT_TZ: the night window and "today" are local
	Now       func() time.Time
	Rand      *rand.Rand // nil = randomly seeded
	// Sleep waits for d or until ctx ends (it returns ctx.Err() then). nil = a real timer.
	// Tests replace it with a function that advances their fake clock.
	Sleep  func(ctx context.Context, d time.Duration) error
	Config Config
	// Alert pushes a short message to the owner (ADMIN_CHAT_IDS). May be nil. Texts never contain personal data.
	Alert func(text string)
}

// Refresher runs the refresh loop.
type Refresher struct {
	d    Deps
	cfg  Config
	plan *Planner
	log  *slog.Logger
	rt   map[string]*runtime
	ids  []string // sorted provider IDs

	warnedMu sync.Mutex
	warned   map[string]bool
}

// runtime is the in-memory state of one provider. Only that provider's loop touches it.
type runtime struct {
	id           string
	prov         provider.Provider
	kind         Kind
	pace         time.Duration
	lastFetch    time.Time
	failed       map[string]struct{} // DIFFERENT schedules that failed in a row (circuit breaker)
	pausedUntil  time.Time
	probeRetryAt time.Time // a failed probe is retried sooner than the normal probe interval
	started      bool
	bulk         provider.BulkFetcher // set for providers with one page for everybody (Cederbaum)
	bulkFails    int                  // failed page downloads in a row
}

// New creates a Refresher.
func New(d Deps) *Refresher {
	cfg := d.Config.withDefaults()
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Loc == nil {
		d.Loc = time.UTC
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sleep == nil {
		d.Sleep = sleepReal
	}
	pl := NewPlanner(d.Loc, d.Rand)
	if cfg.MinNewData > 0 {
		pl.MinNewData = cfg.MinNewData
	}
	r := &Refresher{d: d, cfg: cfg, plan: pl, log: d.Log, rt: map[string]*runtime{}, warned: map[string]bool{}}
	for id, p := range d.Providers {
		kind := Rolling
		if cfg.BlockProviders[id] {
			kind = Block
		}
		rt := &runtime{id: id, prov: p, kind: kind, pace: cfg.pacing(id), failed: map[string]struct{}{}}
		if bf, ok := p.(provider.BulkFetcher); ok {
			rt.bulk = bf
		}
		r.rt[id] = rt
		r.ids = append(r.ids, id)
	}
	sort.Strings(r.ids)
	return r
}

func sleepReal(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Planner exposes the planner (for the status page or tests).
func (r *Refresher) Planner() *Planner { return r.plan }

func (r *Refresher) now() time.Time { return r.d.Now() }

// localDay is "YYYY-MM-DD" in the bot's time zone. Daily counters and the horizon
// maths use it, so "a day" means the same everywhere.
func (r *Refresher) localDay(t time.Time) string { return t.In(r.d.Loc).Format("2006-01-02") }

// Run starts one loop per provider (so a slow, politely paced provider like ALBA never
// holds up the others) and blocks until ctx ends.
func (r *Refresher) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, id := range r.ids {
		wg.Add(1)
		go func(rt *runtime) {
			defer wg.Done()
			t := time.NewTicker(r.cfg.Tick)
			defer t.Stop()
			for {
				r.tickProvider(ctx, rt)
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}(r.rt[id])
	}
	wg.Wait()
}

// Tick looks at every provider once, one after the other. Run does this every 30 s per
// provider; tests call it directly with a fake clock.
func (r *Refresher) Tick(ctx context.Context) {
	for _, id := range r.ids {
		if ctx.Err() != nil {
			return
		}
		r.tickProvider(ctx, r.rt[id])
	}
}

func (r *Refresher) tickProvider(ctx context.Context, rt *runtime) {
	// A bug in one provider's code must not take the whole bot down.
	defer func() {
		if p := recover(); p != nil {
			r.log.Error("refresher: panic", "provider", rt.id)
			r.alert("🚨 Abruf von " + displayName(rt.id) + ": interner Fehler (Panic). Bitte die Logs ansehen.")
		}
	}()
	st, err := r.d.Store.GetProviderState(ctx, rt.id)
	if err != nil {
		r.log.Warn("refresher: cannot read provider state", "provider", rt.id, "class", "database")
		return
	}
	if st.PausedUntil > 0 {
		rt.pausedUntil = time.Unix(st.PausedUntil, 0)
	}
	if r.now().Before(rt.pausedUntil) {
		return
	}
	if rt.bulk != nil {
		r.bulkTick(ctx, rt, st)
		return
	}
	if rt.kind == Block {
		if !rt.started {
			// After a restart: schedules may have been left waiting although the provider has published.
			rt.started = true
			r.releaseWaiting(ctx, rt)
		}
		r.probe(ctx, rt, st)
	}
	r.drain(ctx, rt)
}

// gate says what may happen right now for one fetch.
type gate int

const (
	gateGo   gate = iota // fetch it
	gateSkip             // not this one (it must wait for the night), but look at the next
	gateStop             // nothing more now: paused, budget used up, or shutting down
)

// beforeFetch applies the rules that every background fetch obeys: circuit breaker,
// night window (unless anytime), the daily budget and the pacing between requests.
// On gateGo it has already counted the fetch against today's budget.
func (r *Refresher) beforeFetch(ctx context.Context, rt *runtime, anytime bool) gate {
	if ctx.Err() != nil {
		return gateStop
	}
	now := r.now()
	if now.Before(rt.pausedUntil) {
		return gateStop
	}
	if !anytime && !r.plan.InNightWindow(now) {
		return gateSkip
	}
	used, err := r.d.Store.Stat(ctx, r.localDay(now), "fetches_"+rt.id)
	if err != nil {
		r.log.Warn("refresher: cannot read budget", "provider", rt.id, "class", "database")
		return gateStop
	}
	if used >= r.cfg.budget(rt.id) {
		return gateStop // the rest moves to the next night
	}
	if wait := rt.lastFetch.Add(rt.pace).Sub(now); !rt.lastFetch.IsZero() && wait > 0 {
		if err := r.d.Sleep(ctx, wait); err != nil {
			return gateStop
		}
		// Time passed: the night may be over, the day may have changed.
		now = r.now()
		if !anytime && !r.plan.InNightWindow(now) {
			return gateSkip
		}
		if now.Before(rt.pausedUntil) {
			return gateStop
		}
	}
	rt.lastFetch = now
	if err := r.d.Store.AddStat(ctx, r.localDay(now), "fetches_"+rt.id, 1); err != nil {
		r.log.Warn("refresher: cannot count fetch", "provider", rt.id, "class", "database")
	}
	return gateGo
}

// drain works through everything that is due for one provider, most urgent first.
func (r *Refresher) drain(ctx context.Context, rt *runtime) {
	now := r.now()
	list, err := r.d.Store.DueAddresses(ctx, rt.id, now, r.cfg.DueBatch)
	if err != nil {
		r.log.Warn("refresher: cannot read the queue", "provider", rt.id, "class", "database")
		return
	}
	// 'new' first, then the schedules whose dates end soonest (PLAN.md §3.5: leftovers are
	// ordered by urgency), then by due time. Unknown end = most urgent.
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if (a.Reason == "new") != (b.Reason == "new") {
			return a.Reason == "new"
		}
		if a.DataUntil != b.DataUntil {
			return a.DataUntil < b.DataUntil
		}
		return a.NextRefreshAt < b.NextRefreshAt
	})
	for _, d := range list {
		switch r.beforeFetch(ctx, rt, r.runsAnytime(d, r.now())) {
		case gateStop:
			return
		case gateSkip:
			continue
		}
		r.fetchOne(ctx, rt, d)
	}
}

// runsAnytime: new schedules, retries and schedules with at most 2 days of dates left
// need not wait for the night window (PLAN.md §3.5).
func (r *Refresher) runsAnytime(d store.DueAddress, now time.Time) bool {
	if d.Reason == "new" || d.Reason == "retry" {
		return true
	}
	left, ok := r.plan.DaysLeft(now, d.DataUntil)
	return !ok || left <= 2
}

// probe asks a block provider whether it has published new dates, by fetching the one
// schedule that most chats follow (PLAN.md §3.5).
func (r *Refresher) probe(ctx context.Context, rt *runtime, st store.ProviderState) {
	now := r.now()
	left, known := r.plan.DaysLeft(now, st.PublishedUntil)
	if !known {
		left = 1000
	}
	var due bool
	if !rt.probeRetryAt.IsZero() {
		due = !now.Before(rt.probeRetryAt)
	} else {
		last := time.Unix(st.LastProbeAt, 0)
		due = st.LastProbeAt == 0 || !now.Before(last.Add(ProbeInterval(left, last)))
	}
	if !due {
		return
	}
	cand, ok, err := r.d.Store.ProbeCandidate(ctx, rt.id)
	if err != nil || !ok {
		return
	}
	if r.beforeFetch(ctx, rt, left <= 2) != gateGo {
		return
	}
	if err := r.d.Store.SetProbe(ctx, rt.id, cand.Key, r.now()); err != nil {
		r.log.Warn("refresher: cannot save probe", "provider", rt.id, "class", "database")
	}
	if r.fetchOne(ctx, rt, cand) {
		rt.probeRetryAt = time.Time{}
	} else if ctx.Err() == nil {
		rt.probeRetryAt = r.plan.Retry(r.now(), cand.FailCount+1)
	}
}

// fetchOne fetches one schedule and stores the result. It returns true on success.
// Nothing here logs an address, a street or the error text.
func (r *Refresher) fetchOne(ctx context.Context, rt *runtime, d store.DueAddress) bool {
	pickups, err := r.fetch(ctx, rt, d)
	if ctx.Err() != nil {
		return false // shutting down: not the provider's fault
	}
	now := r.now()
	today := r.localDay(now)
	if err != nil {
		r.failed(ctx, rt, d, errClass(err), now)
		return false
	}

	rows := make([]store.PickupRow, 0, len(pickups))
	for _, p := range pickups {
		if _, ok := r.plan.ParseDay(p.Day); !ok {
			r.failed(ctx, rt, d, "bad_data", now)
			return false
		}
		if p.Type == waste.Other {
			r.warnUnknownLabel(rt.id, p.RawLabel)
		}
		rows = append(rows, store.PickupRow{Day: p.Day, TypeBit: p.Type.Bit(), RawLabel: p.RawLabel, Shifted: p.Shifted})
	}
	dataUntil := ""
	for _, p := range rows {
		if p.Day > dataUntil {
			dataUntil = p.Day
		}
	}
	st, err := r.d.Store.GetProviderState(ctx, rt.id)
	if err != nil {
		r.log.Warn("refresher: cannot read provider state", "provider", rt.id, "class", "database")
		return false
	}
	published := st.PublishedUntil
	if dataUntil > published {
		published = dataUntil
	}
	pl := r.plan.AfterSuccess(Facts{Now: now, DataUntil: dataUntil, PublishedUntil: published, Kind: rt.kind})
	res, err := r.d.Store.ApplyFetchOK(ctx, store.FetchOK{
		Key: d.Key, Provider: rt.id, Pickups: rows, Now: now, Today: today,
		Plan: store.FetchPlan{Reason: pl.Reason, At: pl.At},
	})
	if err != nil {
		r.log.Warn("refresher: cannot store fetch result", "provider", rt.id, "class", "database")
		return false
	}
	rt.failed = map[string]struct{}{}
	r.stat(ctx, today, "fetch_ok_"+rt.id, 1)
	if res.Changed {
		r.stat(ctx, today, "schedule_changed", 1)
		r.log.Info("refresher: schedule changed", "provider", rt.id)
	}
	if res.PublishedAfter > res.PublishedBefore && rt.kind == Block {
		r.releaseWaiting(ctx, rt)
	}
	return true
}

// fetch calls the provider with a timeout.
func (r *Refresher) fetch(ctx context.Context, rt *runtime, d store.DueAddress) ([]provider.Pickup, error) {
	var params map[string]string
	if err := json.Unmarshal([]byte(d.ParamsJSON), &params); err != nil {
		return nil, errors.New("bad params")
	}
	cctx, cancel := context.WithTimeout(ctx, r.cfg.FetchTimeout)
	defer cancel()
	pickups, err := rt.prov.Fetch(cctx, provider.Address{Provider: rt.id, Key: d.Key, Params: params, City: d.City})
	if err != nil {
		return nil, err
	}
	if len(pickups) == 0 {
		// The adapters already refuse this; kept here as a safety net (PLAN.md §3.5 sanity check).
		return nil, errors.New("no pickups")
	}
	return pickups, nil
}

// failed records a failed fetch: backoff for the schedule, and the circuit breaker for the provider.
func (r *Refresher) failed(ctx context.Context, rt *runtime, d store.DueAddress, class string, now time.Time) {
	today := r.localDay(now)
	retryAt := r.plan.Retry(now, d.FailCount+1)
	if _, err := r.d.Store.RecordFetchFail(ctx, d.Key, class, retryAt); err != nil {
		r.log.Warn("refresher: cannot store failure", "provider", rt.id, "class", "database")
	}
	r.stat(ctx, today, "fetch_fail_"+rt.id, 1)
	r.log.Warn("refresher: fetch failed", "provider", rt.id, "class", class)

	// Circuit breaker: several DIFFERENT schedules failing in a row means the provider is
	// down or blocking us, not that one address is odd.
	rt.failed[d.Key] = struct{}{}
	n := len(rt.failed)
	var until time.Time
	if n >= r.cfg.BreakerFails {
		until = now.Add(r.cfg.BreakerPause)
		rt.pausedUntil = until
		rt.failed = map[string]struct{}{}
		r.log.Warn("refresher: provider paused", "provider", rt.id, "failures", n, "hours", r.cfg.BreakerPause.Hours())
		r.alert(pausedText(rt.id, r.cfg.BreakerPause))
	}
	if err := r.d.Store.SetProviderBreaker(ctx, rt.id, n, until); err != nil {
		r.log.Warn("refresher: cannot save breaker", "provider", rt.id, "class", "database")
	}
}

// releaseWaiting gives the waiting schedules of a block provider their fetch times, spread
// over 5-10 days, but only those for which the provider has actually published more.
func (r *Refresher) releaseWaiting(ctx context.Context, rt *runtime) {
	st, err := r.d.Store.GetProviderState(ctx, rt.id)
	if err != nil {
		return
	}
	pub, ok := r.plan.ParseDay(st.PublishedUntil)
	if !ok {
		return
	}
	waiting, err := r.d.Store.WaitingAddresses(ctx, rt.id)
	if err != nil || len(waiting) == 0 {
		return
	}
	var keys, until []string
	for _, w := range waiting {
		du, ok := r.plan.ParseDay(w.DataUntil)
		if ok && pub.Before(du.AddDate(0, 0, r.plan.MinNewData)) {
			continue // nothing newer for this one
		}
		keys = append(keys, w.Key)
		until = append(until, w.DataUntil)
	}
	if len(keys) == 0 {
		return
	}
	times := r.plan.ReleaseTimes(r.now(), until)
	rel := make([]store.Release, len(keys))
	for i := range keys {
		rel[i] = store.Release{Key: keys[i], At: times[i]}
	}
	n, err := r.d.Store.ReleaseWaiting(ctx, rel)
	if err != nil {
		r.log.Warn("refresher: cannot release waiting schedules", "provider", rt.id, "class", "database")
		return
	}
	r.log.Info("refresher: provider published new dates, schedules released", "provider", rt.id, "count", n)
}

// Replan plans the next fetch of one stored schedule from scratch. The bot calls it
// after it saved a new schedule: SavePickups only knows "check again in 28-42 days",
// which may be later than the dates last.
func (r *Refresher) Replan(ctx context.Context, key string) error {
	d, ok, err := r.d.Store.GetAddressInfo(ctx, key)
	if err != nil || !ok {
		return err
	}
	if rt, ok := r.rt[d.Provider]; ok && rt.bulk != nil {
		// Bulk providers are fetched as a whole; the schedule needs no time of its own.
		return r.d.Store.SetNextRefresh(ctx, key, store.FetchPlan{Reason: ReasonBulk})
	}
	kind := Rolling
	if r.cfg.BlockProviders[d.Provider] {
		kind = Block
	}
	st, err := r.d.Store.GetProviderState(ctx, d.Provider)
	if err != nil {
		return err
	}
	published := st.PublishedUntil
	if d.DataUntil > published {
		published = d.DataUntil
	}
	pl := r.plan.AfterSuccess(Facts{Now: r.now(), DataUntil: d.DataUntil, PublishedUntil: published, Kind: kind})
	return r.d.Store.SetNextRefresh(ctx, key, store.FetchPlan{Reason: pl.Reason, At: pl.At})
}

func (r *Refresher) stat(ctx context.Context, day, key string, n int) {
	if err := r.d.Store.AddStat(ctx, day, key, n); err != nil {
		r.log.Warn("refresher: cannot count", "class", "database")
	}
}

// warnUnknownLabel logs each unknown waste label once per process. The label comes from
// the provider's website (not from a user), so it is safe to log; it tells the developer
// which new label to add to the mapping.
func (r *Refresher) warnUnknownLabel(providerID, label string) {
	k := providerID + "\x00" + label
	r.warnedMu.Lock()
	seen := r.warned[k]
	r.warned[k] = true
	r.warnedMu.Unlock()
	if !seen {
		r.log.Warn("unknown waste label", "provider", providerID, "label", label)
		r.alert("ℹ️ Unbekannte Müllart bei " + displayName(providerID) + ": „" + label + "“ (wird als „Sonstiges“ angezeigt).")
	}
}

// errClass reduces an error to a short word. The error text itself may contain an
// address (URLs with street names), and WARN lines are shown on the status page.
func errClass(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return "timeout"
	case errors.Is(err, provider.ErrNotFound):
		return "not_found"
	default:
		return "error"
	}
}

// alert sends a push message to the owner, if alerts are set up.
func (r *Refresher) alert(text string) {
	if r.d.Alert != nil {
		r.d.Alert(text)
	}
}

func displayName(providerID string) string {
	switch providerID {
	case "srh":
		return "Stadtreinigung Hamburg (srh)"
	case "alba_bs":
		return "ALBA Braunschweig (alba_bs)"
	case "cederbaum_bs":
		return "Cederbaum (cederbaum_bs)"
	}
	return providerID
}

func pausedText(providerID string, pause time.Duration) string {
	return fmt.Sprintf("⚠️ %s: mehrere Abrufe hintereinander fehlgeschlagen. Ich pausiere ihn für %.0f Stunden. Details stehen auf der Statusseite.", displayName(providerID), pause.Hours())
}
