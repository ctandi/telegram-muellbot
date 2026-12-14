// Package refresher keeps the stored pickup dates fresh (PLAN.md §3.5) without ever
// putting a spike of requests on a city's website.
//
// It has two halves:
//   - planner.go: pure decisions ("when should this schedule be fetched next?"). No
//     database, no network, no clock of its own, so it can be tested exhaustively.
//   - refresher.go: the loop that looks at the database, calls the providers politely
//     (night window, pacing, daily budget, circuit breaker) and stores the result.
package refresher

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Reasons written to addresses.refresh_reason (PLAN.md §5.3).
const (
	ReasonHorizon = "horizon"
	ReasonVerify  = "verify"
	ReasonWait    = "wait"
)

// Kind says how a provider publishes its dates.
type Kind int

const (
	// Rolling providers (srh) extend their dates continuously, so every schedule is
	// simply refreshed in its horizon window.
	Rolling Kind = iota
	// Block providers (aha, alba_bs) publish new dates for everybody at once. Asking
	// before that is pointless, so schedules wait for the probe (PLAN.md §3.5).
	Block
)

const (
	day = 24 * time.Hour

	// A block provider counts as "has newer dates than this schedule" only if it has
	// published at least this many days beyond the schedule's last day. aha also shows
	// the next 3 dates per bin from its web page, which creep a few days past the end of
	// the year's file; without this margin every such creep would wake all schedules.
	defaultMinNewData = 21
)

// Planner decides when fetches happen. The zero value is not usable: use NewPlanner.
type Planner struct {
	loc *time.Location // all "days" and the night window are local time

	// MinNewData: see defaultMinNewData.
	MinNewData int
	// Night window for routine fetches, as time since local midnight.
	NightStart, NightEnd time.Duration

	mu  sync.Mutex // *rand.Rand is not safe for several goroutines (one loop per provider)
	rnd *rand.Rand
}

// NewPlanner makes a planner. rnd may be nil (then a randomly seeded one is used).
func NewPlanner(loc *time.Location, rnd *rand.Rand) *Planner {
	if loc == nil {
		loc = time.UTC
	}
	if rnd == nil {
		rnd = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	}
	return &Planner{loc: loc, rnd: rnd, MinNewData: defaultMinNewData, NightStart: 1 * time.Hour, NightEnd: 5 * time.Hour}
}

func (p *Planner) float() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rnd.Float64()
}

func (p *Planner) intn(n int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rnd.IntN(n)
}

// Facts is everything the planner needs to know after a successful fetch.
type Facts struct {
	Now            time.Time
	DataUntil      string // last pickup day of the schedule, "YYYY-MM-DD"
	PublishedUntil string // furthest day the provider has published ("" = unknown)
	Kind           Kind
}

// Plan is the decision. Wait means "no fetch at all until the probe sees news" (At is zero).
type Plan struct {
	Reason string
	At     time.Time
	Wait   bool
}

// ParseDay reads "YYYY-MM-DD" as local midnight.
func (p *Planner) ParseDay(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02", s, p.loc)
	return t, err == nil
}

// DaysLeft is how many calendar days the dates still reach (0 = they end today,
// negative = already over). ok is false if dataUntil is empty or malformed.
func (p *Planner) DaysLeft(now time.Time, dataUntil string) (int, bool) {
	d, ok := p.ParseDay(dataUntil)
	if !ok {
		return 0, false
	}
	n := now.In(p.loc)
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, p.loc)
	// Different days can be 23 or 25 hours long (clock change); round.
	return int(math.Round(float64(d.Sub(today)) / float64(day))), true
}

// InNightWindow reports whether routine fetches may run now.
func (p *Planner) InNightWindow(now time.Time) bool {
	n := now.In(p.loc)
	since := time.Duration(n.Hour())*time.Hour + time.Duration(n.Minute())*time.Minute + time.Duration(n.Second())*time.Second
	return since >= p.NightStart && since < p.NightEnd
}

// atNight returns a random moment inside the night window of the given local calendar day.
func (p *Planner) atNight(dayStart time.Time, frac float64) time.Time {
	d := dayStart.In(p.loc)
	base := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, p.loc)
	return base.Add(p.NightStart + time.Duration(frac*float64(p.NightEnd-p.NightStart)))
}

// NextBulk returns a random moment in tomorrow's night window: bulk providers are fetched
// once a day, and the random minute keeps us from always hitting the site at 01:00 sharp.
func (p *Planner) NextBulk(now time.Time) time.Time {
	return p.atNight(now.In(p.loc).AddDate(0, 0, 1), p.float())
}

// pick returns a random moment in [lo, hi). If the window is at least two days long the
// moment is moved into a night window, because routine fetches only run at night anyway;
// choosing it there up front means the night queue is spread out and not piled at 01:00.
func (p *Planner) pick(lo, hi time.Time) time.Time {
	if !hi.After(lo) {
		return lo
	}
	r := lo.Add(time.Duration(p.float() * float64(hi.Sub(lo))))
	if hi.Sub(lo) < 2*day {
		return r
	}
	t := p.atNight(r, p.float())
	if t.Before(lo) {
		t = t.Add(day)
	}
	return t
}

// AfterSuccess plans the next fetch of a schedule right after a successful fetch (or when
// the schedule is first stored). The rules are PLAN.md §3.5:
//
//   - horizon: spread over the 10 days that end 14 days before the dates run out. If that
//     is already (nearly) over: spread over clamp(days_left-4, 1, 10) days from now.
//   - verify: a routine check 28-42 days ahead, as long as that is not inside the horizon window.
//   - wait: block providers only, when nothing newer than the schedule's dates is published.
func (p *Planner) AfterSuccess(f Facts) Plan {
	now := f.Now
	verifyLo, verifyHi := now.Add(28*day), now.Add(42*day)
	du, ok := p.ParseDay(f.DataUntil)
	if !ok {
		return Plan{Reason: ReasonVerify, At: p.pick(verifyLo, verifyHi)}
	}
	ws, we := du.AddDate(0, 0, -24), du.AddDate(0, 0, -14)

	newer := true
	if f.Kind == Block {
		// Unknown publication state counts as "nothing newer": we then ask the probe first.
		pub, ok := p.ParseDay(f.PublishedUntil)
		newer = ok && !pub.Before(du.AddDate(0, 0, p.MinNewData))
	}

	// Far from the end of the dates: a routine check is enough.
	if !verifyHi.After(ws) {
		return Plan{Reason: ReasonVerify, At: p.pick(verifyLo, verifyHi)}
	}
	if !newer {
		return Plan{Reason: ReasonWait, Wait: true}
	}

	// Horizon. Normal case: the window is still ahead. If less than a day of it remains,
	// it is "already too late" and the shortened spread below is used.
	if we.Sub(now) >= day {
		lo := ws
		if lo.Before(now) {
			lo = now
		}
		return Plan{Reason: ReasonHorizon, At: p.pick(lo, we)}
	}
	left, _ := p.DaysLeft(now, f.DataUntil)
	n := left - 4
	if n < 1 {
		n = 1
	}
	if n > 10 {
		n = 10
	}
	return Plan{Reason: ReasonHorizon, At: p.pick(now, now.Add(time.Duration(n)*day))}
}

// Retry returns when to try again after the failCount-th failure in a row:
// 1 h, 4 h, 12 h, 24 h, then daily, each with +-20 % jitter.
func (p *Planner) Retry(now time.Time, failCount int) time.Time {
	base := 24 * time.Hour
	switch {
	case failCount <= 1:
		base = time.Hour
	case failCount == 2:
		base = 4 * time.Hour
	case failCount == 3:
		base = 12 * time.Hour
	}
	jitter := 0.8 + 0.4*p.float()
	return now.Add(time.Duration(float64(base) * jitter))
}

// ReleaseTimes plans the fetch times of schedules that were waiting for a provider to
// publish. dataUntil lists each schedule's last day, MOST URGENT FIRST (the order the
// store returns them). The times are spread over a random 5-10 days, in the same order, so
// the schedules that run out first are fetched first. Nobody is planned later than
// 3 days before their dates run out, if that is still possible.
func (p *Planner) ReleaseTimes(now time.Time, dataUntil []string) []time.Time {
	n := len(dataUntil)
	out := make([]time.Time, n)
	if n == 0 {
		return out
	}
	spreadDays := 5 + p.intn(6) // 5..10
	// Random offsets inside the spread, sorted so that the i-th schedule gets the i-th moment.
	offs := make([]float64, n)
	for i := range offs {
		offs[i] = p.float() * float64(spreadDays)
	}
	sort.Float64s(offs)

	// The first night that is still ahead is day 0.
	ln := now.In(p.loc)
	first := time.Date(ln.Year(), ln.Month(), ln.Day(), 0, 0, 0, 0, p.loc)
	if !now.Before(p.atNight(first, 1)) {
		first = first.AddDate(0, 0, 1)
	}
	for i, o := range offs {
		d := int(o)
		t := p.atNight(first.AddDate(0, 0, d), o-float64(d))
		if t.Before(now) {
			t = now
		}
		if du, ok := p.ParseDay(dataUntil[i]); ok {
			limit := du.AddDate(0, 0, -3)
			if t.After(limit) {
				// Too late for this one: somewhere between now and the limit.
				span := limit.Sub(now)
				if span < time.Hour {
					span = time.Hour
				}
				t = now.Add(time.Duration(p.float() * float64(span)))
			}
		}
		out[i] = t
	}
	return out
}

// ProbeInterval is how long to wait between two probes of a block provider
// (PLAN.md §3.5): every 3-5 days, daily in the last 14 days before the old dates end,
// every 6 hours in the last 2 days. The 3-5 day jitter is derived from the time of the
// last probe, so it needs no stored state and a restart does not change it.
func ProbeInterval(daysLeft int, lastProbe time.Time) time.Duration {
	switch {
	case daysLeft <= 2:
		return 6 * time.Hour
	case daysLeft <= 14:
		return 24 * time.Hour
	}
	h := fnv.New32a()
	h.Write([]byte(strconv.FormatInt(lastProbe.Unix(), 10)))
	return 3*day + time.Duration(h.Sum32()%uint32(2*day/time.Second))*time.Second
}
