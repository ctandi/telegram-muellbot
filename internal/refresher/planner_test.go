package refresher

import (
	"math/rand/v2"
	"sort"
	"testing"
	"time"
	_ "time/tzdata" // the test image may have no system time zone files
)

func berlin(t testing.TB) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func newTestPlanner(t testing.TB, seed uint64) *Planner {
	return NewPlanner(berlin(t), rand.New(rand.NewPCG(seed, 1)))
}

func local(t testing.TB, s string) time.Time {
	t.Helper()
	tm, err := time.ParseInLocation("2006-01-02 15:04", s, berlin(t))
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func inDays(from, t time.Time) float64 { return t.Sub(from).Hours() / 24 }

func TestDaysLeftAndNight(t *testing.T) {
	p := newTestPlanner(t, 1)
	now := local(t, "2030-01-10 23:30")
	if n, ok := p.DaysLeft(now, "2030-01-24"); !ok || n != 14 {
		t.Errorf("DaysLeft = %d %v, want 14", n, ok)
	}
	if n, _ := p.DaysLeft(now, "2030-01-10"); n != 0 {
		t.Errorf("DaysLeft today = %d, want 0", n)
	}
	if n, _ := p.DaysLeft(now, "2030-01-08"); n != -2 {
		t.Errorf("DaysLeft past = %d, want -2", n)
	}
	if _, ok := p.DaysLeft(now, ""); ok {
		t.Error("empty date must not be ok")
	}
	// Across the clock change (2030-03-31) a calendar day still counts as one day.
	if n, _ := p.DaysLeft(local(t, "2030-03-30 12:00"), "2030-04-01"); n != 2 {
		t.Errorf("DaysLeft over DST = %d, want 2", n)
	}
	for _, c := range []struct {
		at   string
		want bool
	}{{"2030-01-10 00:59", false}, {"2030-01-10 01:00", true}, {"2030-01-10 04:59", true}, {"2030-01-10 05:00", false}, {"2030-01-10 12:00", false}} {
		if got := p.InNightWindow(local(t, c.at)); got != c.want {
			t.Errorf("InNightWindow(%s) = %v", c.at, got)
		}
	}
	// The window is local time, not UTC: 01:30 Berlin is 00:30 UTC.
	if !p.InNightWindow(local(t, "2030-01-10 01:30").UTC()) {
		t.Error("night window must use the local zone")
	}
}

func TestAfterSuccessHorizonWindow(t *testing.T) {
	// Dates end in 40 days: verify is 28-42 days ahead but would reach into the horizon
	// window, which starts 24 days before the end (= in 16 days). Rolling provider: horizon.
	now := local(t, "2030-01-10 12:00")
	du := "2030-02-19" // 40 days
	for seed := uint64(0); seed < 200; seed++ {
		p := newTestPlanner(t, seed)
		pl := p.AfterSuccess(Facts{Now: now, DataUntil: du, Kind: Rolling})
		if pl.Reason != ReasonHorizon || pl.Wait {
			t.Fatalf("plan = %+v", pl)
		}
		ws, we := local(t, "2030-01-26 00:00"), local(t, "2030-02-05 00:00")
		// The night snap may move a moment up to a day later in the window's last day (still < we + 5h).
		if pl.At.Before(ws) || pl.At.After(we.Add(5*time.Hour)) {
			t.Fatalf("seed %d: At %v outside the 10 days that end 14 days before the end", seed, pl.At)
		}
		if !p.InNightWindow(pl.At) {
			t.Fatalf("seed %d: a spread moment must be in the night window, got %v", seed, pl.At)
		}
	}
}

func TestAfterSuccessVerify(t *testing.T) {
	now := local(t, "2030-01-10 12:00")
	for seed := uint64(0); seed < 200; seed++ {
		p := newTestPlanner(t, seed)
		pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-06-30", Kind: Rolling})
		d := inDays(now, pl.At)
		// 28-42 days, +1 day because the moment is moved into a night window.
		if pl.Reason != ReasonVerify || d < 27.5 || d > 43 || !p.InNightWindow(pl.At) {
			t.Fatalf("plan = %+v (%.1f days)", pl, d)
		}
	}
	// No dates at all: still a routine check, never a panic.
	p := newTestPlanner(t, 1)
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "", Kind: Block}); pl.Reason != ReasonVerify {
		t.Fatalf("plan = %+v", pl)
	}
}

func TestAfterSuccessTooLateShortensTheSpread(t *testing.T) {
	now := local(t, "2030-01-10 12:00")
	cases := []struct {
		du               string
		minDays, maxDays float64 // where the fetch may land, counted from now
	}{
		{"2030-01-24", 0, 10},     // 14 days left: window is over -> 10 days from now
		{"2030-01-20", 0, 6},      // 10 days left -> 6
		{"2030-01-17", 0, 3},      // 7 days left -> 3
		{"2030-01-14", 0, 1},      // 4 days left -> clamp to 1
		{"2030-01-11", 0, 1},      // 1 day left
		{"2030-01-05", 0, 1},      // already over
		{"2030-01-26", 0, 10},     // 16 days left: only 12 h of the window remain -> shortened spread
		{"2030-01-31", 0, 6.5},    // 21 days left: the window (Jan 7-17) is half over: use the rest
		{"2030-02-03", 0, 9.5},    // 24 days left: window ends in 9.5 days
		{"2030-02-08", 4.5, 14.5}, // 29 days left: the window (Jan 15-25) is still ahead
	}
	for _, c := range cases {
		for seed := uint64(0); seed < 100; seed++ {
			p := newTestPlanner(t, seed)
			pl := p.AfterSuccess(Facts{Now: now, DataUntil: c.du, Kind: Rolling})
			if pl.Reason != ReasonHorizon || pl.Wait {
				t.Fatalf("%s: plan = %+v", c.du, pl)
			}
			d := inDays(now, pl.At)
			// +1.2: the night snap can move a moment into the neighbouring night.
			if d < c.minDays-0.6 || d > c.maxDays+1.2 {
				t.Fatalf("%s seed %d: fetch in %.1f days, want %v..%v", c.du, seed, d, c.minDays, c.maxDays)
			}
			// At least 3 days before the dates really run out (end of the last day), if possible at all.
			du, _ := p.ParseDay(c.du)
			if left, _ := p.DaysLeft(now, c.du); left >= 5 && pl.At.After(du.AddDate(0, 0, -2)) {
				t.Fatalf("%s seed %d: fetch %v is less than 3 days before the dates run out", c.du, seed, pl.At)
			}
		}
	}
}

func TestAfterSuccessBlockProviderWaits(t *testing.T) {
	now := local(t, "2030-01-10 12:00")
	p := newTestPlanner(t, 3)
	// Dates end in 20 days (inside the horizon window), nothing newer published: wait.
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-01-30", PublishedUntil: "2030-01-30", Kind: Block}); !pl.Wait || pl.Reason != ReasonWait || !pl.At.IsZero() {
		t.Fatalf("plan = %+v, want wait", pl)
	}
	// Unknown publication state is also "nothing newer".
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-01-30", Kind: Block}); !pl.Wait {
		t.Fatalf("plan = %+v, want wait", pl)
	}
	// Only a few days of creep past the end (aha's "next 3 dates" table): still wait.
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-01-30", PublishedUntil: "2030-02-08", Kind: Block}); !pl.Wait {
		t.Fatalf("plan = %+v, want wait", pl)
	}
	// A real new block was published: horizon.
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-01-30", PublishedUntil: "2030-06-30", Kind: Block}); pl.Wait || pl.Reason != ReasonHorizon {
		t.Fatalf("plan = %+v, want horizon", pl)
	}
	// Far from the end, a routine check is fine even for block providers.
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-06-30", PublishedUntil: "2030-06-30", Kind: Block}); pl.Reason != ReasonVerify {
		t.Fatalf("plan = %+v, want verify", pl)
	}
	// A rolling provider never waits.
	if pl := p.AfterSuccess(Facts{Now: now, DataUntil: "2030-01-30", PublishedUntil: "2030-01-30", Kind: Rolling}); pl.Wait {
		t.Fatalf("plan = %+v, rolling must not wait", pl)
	}
}

func TestRetryBackoff(t *testing.T) {
	now := local(t, "2030-01-10 12:00")
	want := map[int]time.Duration{1: time.Hour, 2: 4 * time.Hour, 3: 12 * time.Hour, 4: 24 * time.Hour, 5: 24 * time.Hour, 20: 24 * time.Hour}
	for fails, base := range want {
		lo, hi := time.Duration(float64(base)*0.8), time.Duration(float64(base)*1.2)
		minSeen, maxSeen := time.Duration(1<<62), time.Duration(0)
		for seed := uint64(0); seed < 300; seed++ {
			d := newTestPlanner(t, seed).Retry(now, fails).Sub(now)
			if d < lo || d > hi {
				t.Fatalf("fails=%d: delay %v outside +-20%% of %v", fails, d, base)
			}
			minSeen, maxSeen = min(minSeen, d), max(maxSeen, d)
		}
		if maxSeen-minSeen < base/5 {
			t.Errorf("fails=%d: no jitter visible (%v..%v)", fails, minSeen, maxSeen)
		}
	}
}

func TestReleaseTimesSpreadAndOrder(t *testing.T) {
	now := local(t, "2030-01-10 12:00")
	const n = 500
	for seed := uint64(0); seed < 20; seed++ {
		p := newTestPlanner(t, seed)
		var du []string
		for i := 0; i < n; i++ { // already sorted: most urgent first
			du = append(du, time.Date(2030, 3, 1+i/50, 0, 0, 0, 0, time.UTC).Format("2006-01-02"))
		}
		times := p.ReleaseTimes(now, du)
		if len(times) != n {
			t.Fatal("wrong count")
		}
		if !sort.SliceIsSorted(times, func(i, j int) bool { return times[i].Before(times[j]) }) {
			t.Fatal("urgent schedules must be planned first (times must not go backwards)")
		}
		first, last := times[0], times[n-1]
		if span := inDays(first, last); span < 3.5 || span > 11 {
			t.Fatalf("seed %d: spread %.1f days, want about 5-10", seed, span)
		}
		days := map[string]int{}
		for _, tm := range times {
			days[tm.In(p.loc).Format("2006-01-02")]++
			if tm.Before(now) {
				t.Fatal("planned in the past")
			}
		}
		for d, c := range days {
			if c > n/3 {
				t.Fatalf("day %s has %d of %d", d, c, n)
			}
		}
	}
	// Someone whose dates end in 5 days must not be planned for after day 2.
	p := newTestPlanner(t, 7)
	times := p.ReleaseTimes(now, []string{"2030-01-15", "2030-03-01"})
	if times[0].After(local(t, "2030-01-12 00:00")) {
		t.Fatalf("urgent schedule planned too late: %v", times[0])
	}
	if got := p.ReleaseTimes(now, nil); len(got) != 0 {
		t.Fatal("empty in, empty out")
	}
}

func TestProbeInterval(t *testing.T) {
	last := local(t, "2030-01-10 02:00")
	if d := ProbeInterval(1, last); d != 6*time.Hour {
		t.Errorf("last 2 days: %v", d)
	}
	if d := ProbeInterval(2, last); d != 6*time.Hour {
		t.Errorf("2 days: %v", d)
	}
	if d := ProbeInterval(3, last); d != 24*time.Hour {
		t.Errorf("last 14 days: %v", d)
	}
	if d := ProbeInterval(14, last); d != 24*time.Hour {
		t.Errorf("14 days: %v", d)
	}
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		d := ProbeInterval(60, last.Add(time.Duration(i)*time.Minute))
		if d < 3*24*time.Hour || d > 5*24*time.Hour {
			t.Fatalf("interval %v not 3-5 days", d)
		}
		seen[d] = true
		if d != ProbeInterval(60, last.Add(time.Duration(i)*time.Minute)) {
			t.Fatal("interval must be stable for the same last probe")
		}
	}
	if len(seen) < 50 {
		t.Errorf("jitter too small: %d different values", len(seen))
	}
}
