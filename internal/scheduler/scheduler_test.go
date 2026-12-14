package scheduler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/sender"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

var berlin = func() *time.Location { l, _ := time.LoadLocation("Europe/Berlin"); return l }()

// at builds a local time on the test days (Tue 2030-01-15 is the pickup day).
func at(day, hour, min int) time.Time { return time.Date(2030, 1, day, hour, min, 0, 0, berlin) }

// outbox records what the scheduler hands to the send queue.
type outbox struct {
	mu   sync.Mutex
	sent []sender.Message
	full bool
	// auto makes the outbox behave like the real sender: every message is "sent" at once, gets
	// a message ID and OnDone is called. The test clock is read through now.
	auto   bool
	now    *time.Time
	nextID int
}

func (o *outbox) Enqueue(m sender.Message) bool {
	o.mu.Lock()
	if o.full {
		o.mu.Unlock()
		return false
	}
	o.sent = append(o.sent, m)
	auto := o.auto
	o.nextID++
	id := o.nextID
	var at time.Time
	if o.now != nil {
		at = *o.now
	}
	o.mu.Unlock()
	if auto && m.OnDone != nil {
		m.OnDone(sender.Result{MessageID: id, SentAt: at})
	}
	return true
}
func (o *outbox) texts() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, m := range o.sent {
		out = append(out, m.Params.Text)
	}
	return out
}

type env struct {
	st       *store.Store
	out      *outbox
	stripped []int // messages whose buttons were removed
	now      time.Time
}

func (e *env) scheduler() *Scheduler {
	return New(Deps{Store: e.st, Out: e.out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Loc: berlin,
		StripKeyboard: func(_ context.Context, _ int64, msgID int) { e.stripped = append(e.stripped, msgID) }})
}

// newEnv has chat 1 with residual waste on Tue 15.01. and a reminder the evening before (18–19 Uhr).
func newEnv(t *testing.T, offset, windowStartMin int) (*env, int) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	addr := store.AddressRow{Key: "aha:x:1", Provider: "aha", ParamsJSON: "{}", City: "Hannover"}
	if err := st.SavePickups(ctx, addr, []store.PickupRow{
		{Day: "2030-01-15", TypeBit: waste.Residual.Bit(), RawLabel: "Restmüll"},
	}, 30*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSetup(ctx, store.SetupResult{
		ChatID: 1, ZIP: "30159", AreaID: "hannover", AddressLabel: "x", TypesMask: waste.Residual.Bit(),
		Sources: []store.SourceRow{{AddressKey: "aha:x:1", TypesMask: waste.Residual.Bit()}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReminder(ctx, store.Reminder{ChatID: 1, DayOffset: offset, WindowStartMin: windowStartMin}); err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, out: &outbox{}}
	e.out.now = &e.now
	return e, store.Slot(1, offset, windowStartMin)
}

func (e *env) step(t *testing.T, s *Scheduler, now time.Time) {
	t.Helper()
	e.now = now
	if err := s.Step(context.Background(), now); err != nil {
		t.Fatal(err)
	}
}

func TestReminderIsSentOnceAtItsSlot(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0)) // first start: just remembers the time
	e.step(t, s, at(14, slot/60, slot%60-1))
	if n := len(e.out.texts()); n != 0 {
		t.Fatalf("sent %d one minute too early", n)
	}
	e.step(t, s, at(14, slot/60, slot%60))
	got := e.out.texts()
	if len(got) != 1 || !strings.Contains(got[0], "Morgen") || !strings.Contains(got[0], "Restmüll") {
		t.Fatalf("messages = %q", got)
	}
	m := e.out.sent[0]
	if m.Prio != sender.Bulk || m.Params.ChatID != int64(1) {
		t.Errorf("message = %+v", m)
	}
	if !m.PlannedAt.Equal(at(14, slot/60, slot%60)) || !m.WindowEnd.Equal(at(14, 19, 0)) {
		t.Errorf("planned %v, window end %v", m.PlannedAt, m.WindowEnd)
	}
	// The same minute again, and all the later ones: nothing more.
	e.step(t, s, at(14, slot/60, slot%60))
	e.step(t, s, at(14, 22, 0))
	e.step(t, s, at(15, 9, 30))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("%d messages in total, want exactly 1", n)
	}
}

func TestRestartNeitherLosesNorRepeatsReminders(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	e.step(t, e.scheduler(), at(14, 12, 0))
	// The bot is down over the slot and starts again 40 minutes after it: a new Scheduler, same database.
	late := at(14, slot/60, slot%60).Add(40 * time.Minute)
	s2 := e.scheduler()
	e.step(t, s2, late)
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("late reminder: %d messages, want 1", n)
	}
	// A second restart right afterwards must not send it again.
	e.step(t, e.scheduler(), late.Add(time.Minute))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("after another restart: %d messages", n)
	}
}

func TestTooLateReminderIsDroppedAfter9OnPickupDay(t *testing.T) {
	e, _ := newEnv(t, -1, 18*60)
	e.step(t, e.scheduler(), at(14, 12, 0))
	// Down all night: back at 10:00 on the pickup day. The truck has been by; a reminder would only annoy.
	e.step(t, e.scheduler(), at(15, 10, 0))
	if n := len(e.out.texts()); n != 0 {
		t.Fatalf("sent %d reminders after 09:00 on the pickup day", n)
	}
	day := "2030-01-15"
	if v, _ := e.st.Stat(context.Background(), day, "reminders_dropped_late"); v != 1 {
		t.Errorf("reminders_dropped_late = %d, want 1", v)
	}
	// And it must not come back later.
	e.step(t, e.scheduler(), at(15, 12, 0))
	if n := len(e.out.texts()); n != 0 {
		t.Errorf("the dropped reminder came back")
	}
}

func TestMorningReminderSaysToday(t *testing.T) {
	e, slot := newEnv(t, 0, 6*60)
	s := e.scheduler()
	e.step(t, s, at(15, 5, 0))
	e.step(t, s, at(15, slot/60, slot%60))
	got := e.out.texts()
	if len(got) != 1 || !strings.Contains(got[0], "Heute") {
		t.Fatalf("messages = %q", got)
	}
}

func TestNewReminderDoesNotFireForThePast(t *testing.T) {
	e, _ := newEnv(t, -1, 18*60)
	// The very first start happens after the slot: it must not catch up on a reminder that never existed.
	e.step(t, e.scheduler(), at(14, 20, 0))
	e.step(t, e.scheduler(), at(14, 20, 5))
	if n := len(e.out.texts()); n != 0 {
		t.Fatalf("sent %d for the past", n)
	}
}

func TestPausedChatGetsNothing(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	if err := e.st.SetPause(context.Background(), 1, at(20, 0, 0).Unix()); err != nil {
		t.Fatal(err)
	}
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, at(14, slot/60, slot%60))
	if n := len(e.out.texts()); n != 0 {
		t.Fatalf("a paused chat got %d messages", n)
	}
}

func TestFullQueueIsCountedNotFatal(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	e.out.full = true
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, at(14, slot/60, slot%60))
	if v, _ := e.st.Stat(context.Background(), "2030-01-14", "reminders_dropped_queue"); v != 1 {
		t.Errorf("reminders_dropped_queue = %d, want 1", v)
	}
}

func TestBeatIsCalledOnEveryStep(t *testing.T) {
	e, _ := newEnv(t, -1, 18*60)
	n := 0
	s := New(Deps{Store: e.st, Out: e.out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Loc: berlin, Beat: func() { n++ }})
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, at(14, 12, 0)) // nothing new: still a heartbeat
	e.step(t, s, at(14, 12, 5))
	if n != 3 {
		t.Errorf("beats = %d, want 3", n)
	}
}

// If the bot stops while a reminder still waits in the queue, the next start must send it.
func TestReminderCancelledAtShutdownIsSentAfterRestart(t *testing.T) {
	e, slot := newEnv(t, -1, 18*60)
	s := e.scheduler()
	e.step(t, s, at(14, 12, 0))
	e.step(t, s, at(14, slot/60, slot%60))
	if len(e.out.sent) != 1 {
		t.Fatalf("setup: %d messages", len(e.out.sent))
	}
	// The queue is stopped before it sent anything.
	e.out.sent[0].OnDone(sender.Result{Err: sender.ErrStopped})
	e.out.sent = nil

	e.step(t, e.scheduler(), at(14, slot/60, slot%60).Add(5*time.Minute))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("after restart %d messages, want the cancelled one again", n)
	}
	e.step(t, e.scheduler(), at(14, 22, 0))
	if n := len(e.out.texts()); n != 1 {
		t.Fatalf("sent twice: %d", n)
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func sender_stopped() sender.Result { return sender.Result{Err: sender.ErrStopped} }

// bsEnv is a chat in Braunschweig whose blue bin may come from ALBA and from Cederbaum
// (PLAN.md §3.6). mode is the SourceRow flags of both sources.
func bsEnv(t *testing.T, mode func(*store.SourceRow), cederbaum bool) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.UpsertChat(ctx, 1, "private", "de", "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	paper, residual := waste.Paper.Bit(), waste.Residual.Bit()
	if err := st.SavePickups(ctx, store.AddressRow{Key: "alba_bs:a|7", Provider: "alba_bs", ParamsJSON: "{}", City: "Braunschweig"},
		[]store.PickupRow{{Day: "2030-01-16", TypeBit: residual, RawLabel: "Restmüll"}, {Day: "2030-01-16", TypeBit: paper, RawLabel: "Papier"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	alba := store.SourceRow{AddressKey: "alba_bs:a|7", TypesMask: residual | paper}
	sources := []store.SourceRow{alba}
	if cederbaum {
		if err := st.SavePickups(ctx, store.AddressRow{Key: "cederbaum_bs:A", Provider: "cederbaum_bs", ParamsJSON: "{}", City: "Braunschweig"},
			[]store.PickupRow{{Day: "2030-01-16", TypeBit: paper, RawLabel: "Blaue Tonne"}}, time.Hour); err != nil {
			t.Fatal(err)
		}
		sources = append(sources, store.SourceRow{AddressKey: "cederbaum_bs:A", TypesMask: paper})
	}
	for i := range sources {
		mode(&sources[i])
	}
	if err := st.SaveSetup(ctx, store.SetupResult{ChatID: 1, ZIP: "38100", AreaID: "braunschweig", AddressLabel: "x",
		TypesMask: residual | paper, Sources: sources}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReminder(ctx, store.Reminder{ChatID: 1, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, out: &outbox{}}
	e.out.now = &e.now
	return e
}

func (e *env) bsScheduler() *Scheduler {
	return New(Deps{Store: e.st, Out: e.out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Loc: berlin,
		StripKeyboard: func(context.Context, int64, int) {},
		// In Braunschweig only the blue bin has a choice of services.
		ChoiceBins: func(areaID string) int {
			if areaID == "braunschweig" {
				return waste.Paper.Bit()
			}
			return 0
		}})
}

func sendOne(t *testing.T, e *env) string {
	t.Helper()
	s := e.bsScheduler()
	slot := store.Slot(1, -1, 18*60)
	e.step(t, s, at(15, 12, 0))
	e.step(t, s, at(15, slot/60, slot%60))
	got := e.out.texts()
	if len(got) != 1 {
		t.Fatalf("messages = %q, want exactly one", got)
	}
	return got[0]
}

// The household said "both": the reminder names the services for the blue bin, and only for it.
func TestReminderNamesBothServicesOnlyForTheBinWithAChoice(t *testing.T) {
	text := sendOne(t, bsEnv(t, func(r *store.SourceRow) { r.Both = true }, true))
	if !strings.Contains(text, "Papier (ALBA + Cederbaum)") {
		t.Errorf("the blue bin should name both services:\n%s", text)
	}
	if strings.Contains(text, "Restmüll (") {
		t.Errorf("residual waste has only one service and must not name it:\n%s", text)
	}
}

// One service, chosen by the household: nothing to explain, so no name.
func TestReminderStaysQuietWithOneChosenService(t *testing.T) {
	text := sendOne(t, bsEnv(t, func(*store.SourceRow) {}, false))
	if strings.Contains(text, "ALBA") || strings.Contains(text, "Cederbaum") {
		t.Errorf("a single chosen service is not named:\n%s", text)
	}
}

// "Weiß nicht" with one service delivering: the name is shown anyway, so the household learns it.
func TestReminderNamesTheServiceWhenTheHouseholdIsUnsure(t *testing.T) {
	text := sendOne(t, bsEnv(t, func(r *store.SourceRow) { r.Unsure = true }, false))
	if !strings.Contains(text, "Papier (ALBA)") {
		t.Errorf("an unsure household should see the service name:\n%s", text)
	}
}
