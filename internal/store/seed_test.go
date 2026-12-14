package store

import (
	"context"
	"sort"
	"testing"
	"time"
)

// The load test from PLAN.md §5.7: with 10,000 chats the per-minute reminder query must stay fast.
// The plan's goal is 20 ms; the test allows 100 ms (p95) so a slow CI machine doesn't fail it for no reason.
func TestDueRemindersStayFastWith10000Chats(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	loc, _ := time.LoadLocation("Europe/Berlin")
	today := time.Date(2030, 1, 14, 0, 0, 0, 0, loc)
	if err := s.Seed(ctx, 10000, today); err != nil {
		t.Fatal(err)
	}
	c, err := s.CountChats(ctx)
	if err != nil || c.Private != 10000 {
		t.Fatalf("counts = %+v, %v", c, err)
	}

	// Every day for a month, every minute of the busiest window. A busy machine can make a single
	// call slow, so the check looks at the 95th percentile (and only a very loose limit on the worst).
	var times []time.Duration
	total := 0
	for d := 0; d < 30; d++ {
		day := today.AddDate(0, 0, d).Format("2006-01-02")
		for min := 15 * 60; min < 16*60; min++ {
			start := time.Now()
			due, err := s.DueReminders(ctx, day, min, min+1, today.Add(time.Duration(min)*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			times = append(times, time.Since(start))
			total += len(due)
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	p95, worst := times[len(times)*95/100], times[len(times)-1]
	t.Logf("p95 %v, slowest %v, %d reminder rows over 30 days", p95, worst, total)
	if total == 0 {
		t.Fatal("the seeded chats should produce reminders")
	}
	if p95 > 100*time.Millisecond || worst > 2*time.Second {
		t.Errorf("per-minute query: p95 %v, slowest %v; want p95 < 100 ms (goal 20 ms) and slowest < 2 s", p95, worst)
	}

	if err := s.Unseed(ctx); err != nil {
		t.Fatal(err)
	}
	c, _ = s.CountChats(ctx)
	if c.Private != 0 {
		t.Errorf("Unseed left %d chats", c.Private)
	}
}

func BenchmarkDueReminders10000(b *testing.B) {
	ctx := context.Background()
	s, err := Open(ctx, b.TempDir()+"/bench.db")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	loc, _ := time.LoadLocation("Europe/Berlin")
	today := time.Date(2030, 1, 14, 0, 0, 0, 0, loc)
	if err := s.Seed(ctx, 10000, today); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		min := 15*60 + i%60
		if _, err := s.DueReminders(ctx, "2030-01-15", min, min+1, today); err != nil {
			b.Fatal(err)
		}
	}
}

// The status page asks for its numbers once a minute. With 10,000 chats that must still take well
// under a second, or the page (and the database) would be busy for no reason.
func TestDashboardStaysFastWith10000Chats(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	loc, _ := time.LoadLocation("Europe/Berlin")
	today := time.Date(2030, 1, 14, 0, 0, 0, 0, loc)
	if err := s.Seed(ctx, 10000, today); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	d, err := s.Dashboard(ctx, today.Add(12*time.Hour), loc, 128)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if d.Users.Total != 10000 {
		t.Errorf("total = %d", d.Users.Total)
	}
	if took > 2*time.Second {
		t.Errorf("the dashboard queries took %v with 10,000 chats, want well under 2 s", took)
	}
	t.Logf("dashboard with 10,000 chats: %v", took)
}
