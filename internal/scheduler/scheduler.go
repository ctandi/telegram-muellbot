// Package scheduler sends the reminders. Once every 30 seconds it looks at the minutes that
// have passed since it last looked, finds the reminders whose fixed minute lies in them
// (PLAN.md §4.5), and hands one message per reminder and pickup day to the send queue.
// The same step sends the follow-ups and snoozed reminders that have become due (§4.6).
package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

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
	// StripKeyboard removes the buttons of an older reminder message, so only the newest one has
	// live buttons (PLAN.md §4.6). nil = do nothing.
	StripKeyboard func(ctx context.Context, chatID int64, msgID int)
	// ChoiceBins says which bins of an area have a service choice (e.g. Braunschweig's paper bin).
	// Lines of those bins name their service when the household has both or doesn't know which one
	// it has (PLAN.md §3.6). nil = no bin has a choice.
	ChoiceBins func(areaID string) int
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
	if err := s.reminders(ctx, now); err != nil {
		return err
	}
	if err := s.nags(ctx, now); err != nil {
		return err
	}
	s.d.Beat()
	return nil
}

// reminders sends the reminders whose minute has come since the last step.
func (s *Scheduler) reminders(ctx context.Context, now time.Time) error {
	loc := s.d.Loc
	nowMin := now.In(loc).Truncate(time.Minute)

	raw, ok, err := s.d.Store.MetaGet(ctx, metaCursor)
	if err != nil {
		return err
	}
	if !ok {
		// First start ever: nothing to catch up on. A reminder created later must not fire "for the past".
		return s.d.Store.MetaSet(ctx, metaCursor, strconv.FormatInt(nowMin.Unix(), 10))
	}
	secs, _ := strconv.ParseInt(raw, 10, 64)
	cursor := time.Unix(secs, 0).In(loc)
	if cursor.Before(nowMin.Add(-maxCatchUp)) {
		cursor = nowMin.Add(-maxCatchUp)
	}
	if !cursor.Before(nowMin) { // nothing new since the last step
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
	return s.d.Store.MetaSet(ctx, metaCursor, strconv.FormatInt(nowMin.Unix(), 10))
}

// group is everything one reminder announces for one pickup day.
type group struct {
	reminderID int64
	chatID     int64
	lang       string
	sendMin    int
	pickupDay  string
	areaID     string
	items      []screens.Item
	seen       map[int]bool
	// Which services delivered each bin of this reminder and the strongest operator mode, to name
	// the service in the message when needed.
	origins map[int]*origin
}

// origin collects where the lines of one bin came from.
type origin struct {
	providers []string
	mode      int
}

// queue turns the due rows of one local day into messages.
func (s *Scheduler) queue(ctx context.Context, day time.Time, due []store.DueReminder, now time.Time) error {
	var groups []*group
	idx := map[string]*group{}
	for _, r := range due {
		k := strconv.FormatInt(r.ReminderID, 10) + "/" + r.PickupDay
		g := idx[k]
		if g == nil {
			g = &group{reminderID: r.ReminderID, chatID: r.ChatID, lang: r.Lang, sendMin: r.SendMin, pickupDay: r.PickupDay,
				areaID: r.AreaID, seen: map[int]bool{}, origins: map[int]*origin{}}
			idx[k] = g
			groups = append(groups, g)
		}
		// The same bin can come from two sources (e.g. two services): list it once, but remember both.
		o := g.origins[r.TypeBit]
		if o == nil {
			o = &origin{}
			g.origins[r.TypeBit] = o
		}
		o.providers = append(o.providers, r.Provider)
		if r.Mode > o.mode {
			o.mode = r.Mode
		}
		if g.seen[r.TypeBit] {
			continue
		}
		g.seen[r.TypeBit] = true
		ty, _ := waste.FromBit(r.TypeBit)
		g.items = append(g.items, screens.Item{Type: ty, Label: r.RawLabel, Shifted: r.Shifted})
	}
	for _, g := range groups {
		choice := 0
		if s.d.ChoiceBins != nil {
			choice = s.d.ChoiceBins(g.areaID)
		}
		for i := range g.items {
			bit := g.items[i].Type.Bit()
			if o := g.origins[bit]; o != nil {
				sort.Strings(o.providers)
				g.items[i].Operators = screens.OperatorsFor(uniqueStrings(o.providers), o.mode, choice&bit != 0)
			}
		}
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
		// In a group the person whose turn it is gets named (PLAN.md §4.7). The duty is fixed once per
		// pickup day, so a second reminder for the same day names the same person.
		if g.chatID < 0 {
			if d, ok, err := s.d.Store.AssignDuty(ctx, g.chatID, g.pickupDay); err != nil {
				s.d.Log.Warn("cannot assign the duty", "err", "database")
			} else if ok && d.Name != "" {
				scr = screens.WithDuty(g.lang, scr, screens.Duty{UserID: d.UserID, Name: d.Name})
			}
		}
		msg := sender.Message{
			Params:    sendParams(g.chatID, scr),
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
				s.recordSent(g.chatID, g.pickupDay, r, false)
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

// sendParams makes the Telegram call for a screen. Reminders that mention the person on duty are
// HTML, so they need the parse mode.
func sendParams(chatID int64, scr screens.Screen) *tg.SendMessageParams {
	p := &tg.SendMessageParams{ChatID: chatID, Text: scr.Text, ReplyMarkup: scr.Keyboard}
	if scr.HTML {
		p.ParseMode = models.ParseModeHTML
	}
	return p
}

func uniqueStrings(in []string) []string {
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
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

// ---- follow-ups and snoozes (PLAN.md §4.6) ------------------------------------------------

// maxNagsPerStep bounds one pass; the next step (30 s later) takes the rest.
const maxNagsPerStep = 200

// nextNag plans the next regular follow-up after a message that was sent at sentAt: one interval
// later, but only if the message went out on a day before the pickup, the new time is on the
// same local day, and it is not after the cut-off ("nicht mehr nachfassen nach"). Zero = none.
func (s *Scheduler) nextNag(chat store.Chat, sentAt time.Time, pickupDay string) time.Time {
	if chat.NagIntervalMin <= 0 {
		return time.Time{}
	}
	sent := sentAt.In(s.d.Loc)
	if dayOf(sent) >= pickupDay {
		return time.Time{} // sent on the pickup day itself: no regular follow-ups
	}
	next := sent.Add(time.Duration(chat.NagIntervalMin) * time.Minute)
	if dayOf(next) != dayOf(sent) || minuteOfDay(next) > chat.NagUntilMin {
		return time.Time{}
	}
	return next
}

// recordSent notes that a reminder or follow-up was sent: it is now the message with live
// buttons, the next follow-up is planned, and the buttons of the previous message are removed.
func (s *Scheduler) recordSent(chatID int64, pickupDay string, r sender.Result, followUp bool) {
	ctx := context.Background()
	sentAt := r.SentAt
	if sentAt.IsZero() {
		sentAt = s.d.Now()
	}
	var next time.Time
	if chat, ok, err := s.d.Store.GetChat(ctx, chatID); err == nil && ok {
		next = s.nextNag(chat, sentAt, pickupDay)
	}
	prev, err := s.d.Store.NoticeSent(ctx, chatID, pickupDay, r.MessageID, next, followUp)
	if err != nil {
		s.d.Log.Warn("cannot record a sent reminder", "err", "database")
		return
	}
	if prev != 0 && s.d.StripKeyboard != nil {
		s.d.StripKeyboard(ctx, chatID, prev)
	}
}

// nags sends the follow-ups and snoozed reminders that are due.
func (s *Scheduler) nags(ctx context.Context, now time.Time) error {
	due, err := s.d.Store.DueNags(ctx, now, maxNagsPerStep)
	if err != nil {
		return err
	}
	local := now.In(s.d.Loc)
	today := dayOf(local)
	for _, d := range due {
		// Nothing is sent after 09:00 on the pickup day, to a paused chat, or to one that can't be reached.
		deadline := parseDay(d.PickupDay, s.d.Loc).Add(lateLimitHour * time.Hour)
		if !d.Active || d.PausedUntil > now.Unix() || now.After(deadline) {
			if err := s.d.Store.ClearNag(ctx, d.ChatID, d.PickupDay); err != nil {
				return err
			}
			continue
		}
		claimed, err := s.d.Store.ClaimNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt)
		if err != nil {
			return err
		}
		if !claimed {
			continue // somebody pressed "Rausgestellt" or snoozed again in the meantime
		}
		rows, err := s.d.Store.ChatPickups(ctx, d.ChatID, d.PickupDay, d.PickupDay)
		if err != nil {
			_ = s.d.Store.RestoreNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt)
			return err
		}
		if len(rows) == 0 {
			continue // the dates changed: nothing to remind about, the claim stays
		}
		items := make([]screens.Item, 0, len(rows))
		choice := 0
		if s.d.ChoiceBins != nil {
			choice = s.d.ChoiceBins(d.AreaID)
		}
		for _, r := range rows {
			ty, _ := waste.FromBit(r.TypeBit)
			items = append(items, screens.Item{Type: ty, Label: r.RawLabel, Shifted: r.Shifted,
				Operators: screens.OperatorsFor(r.Providers, r.Mode, choice&r.TypeBit != 0)})
		}
		scr := screens.FollowUpMessage(d.Lang, d.PickupDay, today, items)
		// A follow-up names the same person as the first reminder, unless they left the rotation since.
		if d.ChatID < 0 {
			if duty, ok, err := s.d.Store.DutyFor(ctx, d.ChatID, d.PickupDay); err == nil && ok && duty.Name != "" {
				scr = screens.WithDuty(d.Lang, scr, screens.Duty{UserID: duty.UserID, Name: duty.Name})
			}
		}
		planned := time.Unix(d.NextNagAt, 0)
		msg := sender.Message{
			Params:    sendParams(d.ChatID, scr),
			Prio:      sender.Bulk,
			PlannedAt: planned,
			OnDone: func(r sender.Result) {
				if errors.Is(r.Err, sender.ErrStopped) {
					// Shutting down with the message still queued: it is due again at the next start.
					if err := s.d.Store.RestoreNag(context.Background(), d.ChatID, d.PickupDay, d.NextNagAt); err != nil {
						s.d.Log.Warn("cannot undo a follow-up claim", "err", "database")
					}
					return
				}
				if r.Err != nil {
					return
				}
				s.stat(context.Background(), today, "followups")
				s.recordSent(d.ChatID, d.PickupDay, r, true)
			},
		}
		if !s.d.Out.Enqueue(msg) {
			_ = s.d.Store.RestoreNag(ctx, d.ChatID, d.PickupDay, d.NextNagAt)
			s.stat(ctx, today, "reminders_dropped_queue")
			s.d.Log.Warn("send queue is full, a follow-up was held back")
		}
	}
	return nil
}
