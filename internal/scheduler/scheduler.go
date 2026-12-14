// Package scheduler sends the reminders. Once every 30 seconds it looks at the minutes that
// have passed since it last looked, finds the reminders whose fixed minute lies in them
// (PLAN.md §4.5), and hands one message per reminder and pickup day to the send queue.
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	tg "github.com/go-telegram/bot"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/sender"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

const (
	// metaCursor is the last minute that was processed (Unix seconds).
	metaCursor = "scheduler_cursor"
	// maxCatchUp is how far back a restarted bot looks for missed reminders.
	maxCatchUp = 24 * time.Hour
	// lateLimitHour: a late reminder is still sent until this hour on the pickup day, and dropped after
	// that (the truck has been by then).
	lateLimitHour = 9
	tickEvery     = 30 * time.Second
)

// Outbox is the send queue (internal/sender.Sender).
type Outbox interface {
	Enqueue(m sender.Message) bool
}

// Deps are the things the scheduler needs.
type Deps struct {
	Store *store.Store
	Out   Outbox
	Log   *slog.Logger
	Loc   *time.Location   // all reminder times are local times in this zone
	Now   func() time.Time // nil = time.Now
	Beat  func()           // called after every successful step: the health check's heartbeat
}

// Scheduler finds and queues due reminders.
type Scheduler struct {
	d  Deps
	mu sync.Mutex // guards putBack: several cancelled reminders may rewind the cursor at once
}

// New creates the scheduler.
func New(d Deps) *Scheduler {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Beat == nil {
		d.Beat = func() {}
	}
	return &Scheduler{d: d}
}

// Run steps every 30 seconds until ctx is done.
func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	for {
		if err := s.Step(ctx, s.d.Now()); err != nil && ctx.Err() == nil {
			s.d.Log.Error("scheduler step failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func dayOf(t time.Time) string    { return t.Format("2006-01-02") }
func minuteOfDay(t time.Time) int { return t.Hour()*60 + t.Minute() }
func parseDay(d string, loc *time.Location) time.Time {
	t, _ := time.ParseInLocation("2006-01-02", d, loc)
	return t
}

// Step handles all minutes after the stored cursor up to `now`. It is safe to call it again
// for the same time: the reminder log prevents duplicates.
func (s *Scheduler) Step(ctx context.Context, now time.Time) error {
	loc := s.d.Loc
	nowMin := now.In(loc).Truncate(time.Minute)

	raw, ok, err := s.d.Store.MetaGet(ctx, metaCursor)
	if err != nil {
		return err
	}
	if !ok {
		// First start ever: nothing to catch up on. A reminder created later must not fire "for the past".
		s.d.Beat()
		return s.d.Store.MetaSet(ctx, metaCursor, strconv.FormatInt(nowMin.Unix(), 10))
	}
	secs, _ := strconv.ParseInt(raw, 10, 64)
	cursor := time.Unix(secs, 0).In(loc)
	if cursor.Before(nowMin.Add(-maxCatchUp)) {
		cursor = nowMin.Add(-maxCatchUp)
	}
	if !cursor.Before(nowMin) { // nothing new since the last step
		s.d.Beat()
		return nil
	}

	start := cursor.Add(time.Minute)
	for d := parseDay(dayOf(start), loc); !d.After(nowMin); d = d.AddDate(0, 0, 1) {
		from, to := 0, 24*60-1
		if dayOf(d) == dayOf(start) {
			from = minuteOfDay(start)
		}
		if dayOf(d) == dayOf(nowMin) {
			to = minuteOfDay(nowMin)
		}
		due, err := s.d.Store.DueReminders(ctx, dayOf(d), from, to, now)
		if err != nil {
			return err // the cursor stays, so the next step tries the same minutes again
		}
		if err := s.queue(ctx, d, due, now.In(loc)); err != nil {
			return err
		}
	}
	if err := s.d.Store.MetaSet(ctx, metaCursor, strconv.FormatInt(nowMin.Unix(), 10)); err != nil {
		return err
	}
	s.d.Beat()
	return nil
}

// group is everything one reminder announces for one pickup day.
type group struct {
	reminderID int64
	chatID     int64
	lang       string
	sendMin    int
	pickupDay  string
	items      []screens.Item
	seen       map[int]bool
}

// queue turns the due rows of one local day into messages.
func (s *Scheduler) queue(ctx context.Context, day time.Time, due []store.DueReminder, now time.Time) error {
	var groups []*group
	idx := map[string]*group{}
	for _, r := range due {
		k := strconv.FormatInt(r.ReminderID, 10) + "/" + r.PickupDay
		g := idx[k]
		if g == nil {
			g = &group{reminderID: r.ReminderID, chatID: r.ChatID, lang: r.Lang, sendMin: r.SendMin, pickupDay: r.PickupDay, seen: map[int]bool{}}
			idx[k] = g
			groups = append(groups, g)
		}
		// The same bin can come from two sources (e.g. two services): list it once.
		if g.seen[r.TypeBit] {
			continue
		}
		g.seen[r.TypeBit] = true
		ty, _ := waste.FromBit(r.TypeBit)
		g.items = append(g.items, screens.Item{Type: ty, Label: r.RawLabel, Shifted: r.Shifted})
	}
	if len(groups) == 0 {
		return nil
	}

	// Write the log BEFORE sending: a crash in between loses at most one reminder, but never sends one twice.
	entries := make([]store.LogEntry, len(groups))
	for i, g := range groups {
		entries[i] = store.LogEntry{ReminderID: g.reminderID, PickupDay: g.pickupDay}
	}
	if err := s.d.Store.LogReminders(ctx, entries, now); err != nil {
		return err
	}

	today := dayOf(now)
	statDay := today
	for _, g := range groups {
		slot := day.Add(time.Duration(g.sendMin) * time.Minute)
		windowEnd := day.Add(time.Duration(g.sendMin/60*60+60) * time.Minute)
		deadline := parseDay(g.pickupDay, s.d.Loc).Add(lateLimitHour * time.Hour)
		if now.After(deadline) {
			s.stat(ctx, statDay, "reminders_dropped_late")
			continue
		}
		scr := screens.ReminderMessage(g.lang, g.pickupDay, today, g.items)
		msg := sender.Message{
			Params:    &tg.SendMessageParams{ChatID: g.chatID, Text: scr.Text},
			Prio:      sender.Bulk,
			PlannedAt: slot,
			WindowEnd: windowEnd,
			OnDone: func(r sender.Result) {
				if errors.Is(r.Err, sender.ErrStopped) {
					// Shutting down with the message still queued: let the next start send it.
					s.putBack(g.reminderID, g.pickupDay, slot)
					return
				}
				if r.Err != nil {
					return // the sender already logged and counted it
				}
				s.stat(context.Background(), statDay, "reminders_sent")
				if r.SentAt.After(windowEnd) {
					s.stat(context.Background(), statDay, "reminders_late")
				}
			},
		}
		if !s.d.Out.Enqueue(msg) {
			s.stat(ctx, statDay, "reminders_dropped_queue")
			s.d.Log.Warn("send queue is full, a reminder was dropped")
		}
	}
	return nil
}

func (s *Scheduler) stat(ctx context.Context, day, key string) {
	if err := s.d.Store.AddStat(ctx, day, key, 1); err != nil {
		s.d.Log.Warn("cannot count", "key", key, "err", "database")
	}
}

// putBack makes a reminder that was cancelled in the queue (shutdown) come up again at the next
// start: its log entry is removed, and the cursor moves back to just before its slot, because the
// scan only looks at minutes after the cursor.
func (s *Scheduler) putBack(reminderID int64, pickupDay string, slot time.Time) {
	ctx := context.Background()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.d.Store.UnlogReminder(ctx, reminderID, pickupDay); err != nil {
		s.d.Log.Warn("cannot undo a reminder log entry", "err", "database")
		return
	}
	target := slot.Add(-time.Minute).Truncate(time.Minute).Unix()
	if raw, ok, err := s.d.Store.MetaGet(ctx, metaCursor); err == nil && ok {
		if cur, _ := strconv.ParseInt(raw, 10, 64); cur <= target {
			return // the cursor is already early enough
		}
	}
	if err := s.d.Store.MetaSet(ctx, metaCursor, strconv.FormatInt(target, 10)); err != nil {
		s.d.Log.Warn("cannot move the scheduler cursor back", "err", "database")
	}
}
