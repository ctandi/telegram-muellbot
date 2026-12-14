package sender

import (
	"sort"
	"time"
)

// Stats are the numbers for the status page (PLAN.md §6). Only totals: nothing here can
// identify a chat.
type Stats struct {
	QueueLen         int           // messages waiting (both priorities, not those being sent right now)
	BulkLen          int           // of which Bulk
	OldestAge        time.Duration // how long the oldest waiting Bulk message has been waiting
	P95Delay         time.Duration // today: 95 % of the reminders were sent within this long after their planned slot
	OutsideWindow    int           // today: messages sent after their window ended (the target is 0)
	PeakPerMinute    int           // today: the most messages sent within one clock minute
	SentToday        int
	FailedToday      int
	RateLimitedToday int  // how often Telegram answered 429 today
	Paused           bool // a 429 pause is running right now
}

// Stats returns the current numbers. It looks at every waiting Bulk message to find the
// oldest one, so call it rarely (the status page caches it for a minute anyway).
func (s *Sender) Stats() Stats {
	now := s.o.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollDay(now)

	st := Stats{
		QueueLen:         s.lanes[Interactive].len() + s.lanes[Bulk].len(),
		BulkLen:          s.lanes[Bulk].len(),
		OutsideWindow:    s.outside,
		PeakPerMinute:    s.peak,
		SentToday:        s.sentToday,
		FailedToday:      s.failedToday,
		RateLimitedToday: s.limited,
		Paused:           now.Before(s.pausedUntil),
	}
	var oldest time.Time
	consider := func(items []*item) {
		for _, it := range items {
			if oldest.IsZero() || it.enqueuedAt.Before(oldest) {
				oldest = it.enqueuedAt
			}
		}
	}
	consider(s.lanes[Bulk].ready)
	consider(s.lanes[Bulk].delayed)
	if !oldest.IsZero() {
		st.OldestAge = max(0, now.Sub(oldest))
	}
	if n := len(s.delays); n > 0 {
		sorted := make([]time.Duration, n)
		copy(sorted, s.delays)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		// Nearest-rank p95: the smallest value that at least 95 % of the samples do not exceed.
		idx := (n*95+99)/100 - 1
		st.P95Delay = sorted[idx]
	}
	return st
}

// rollDay starts the daily counters afresh when the calendar day (in the configured
// time zone) has changed. Caller holds s.mu.
func (s *Sender) rollDay(now time.Time) {
	day := now.In(s.o.Loc).Format("2006-01-02")
	if day == s.day {
		return
	}
	s.day = day
	s.sentToday, s.failedToday, s.outside, s.limited = 0, 0, 0, 0
	s.minuteKey, s.curMinute, s.peak = 0, 0, 0
	s.delays, s.delayNext = nil, 0
}

// recordSuccess updates the daily counters after a message was sent.
func (s *Sender) recordSuccess(it *item, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollDay(now)
	s.sentToday++

	// Messages per clock minute, and the best minute so far.
	if key := now.Unix() / 60; key != s.minuteKey {
		s.minuteKey, s.curMinute = key, 0
	}
	s.curMinute++
	if s.curMinute > s.peak {
		s.peak = s.curMinute
	}

	if it.m.Prio != Bulk {
		return
	}
	if !it.m.PlannedAt.IsZero() {
		d := max(0, now.Sub(it.m.PlannedAt))
		if len(s.delays) < maxDelaySample {
			s.delays = append(s.delays, d)
		} else { // ring: overwrite the oldest sample
			s.delays[s.delayNext] = d
			s.delayNext = (s.delayNext + 1) % maxDelaySample
		}
	}
	if !it.m.WindowEnd.IsZero() && now.After(it.m.WindowEnd) {
		s.outside++
	}
}
