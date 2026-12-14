package sender

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// fakeClock is time that only moves when the test (or the sender's pacing) says so, so
// "wait 60 seconds" takes no real time.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// start is a minute boundary, so that "messages per minute" tests are not split by accident.
var start = time.Date(2031, 6, 15, 15, 0, 0, 0, time.UTC)

type call struct {
	chat int64
	text string
	at   time.Time
	paid bool
}

// fakeAPI records every call. fn (optional) decides the answer from the call number (1-based).
type fakeAPI struct {
	clock *fakeClock
	mu    sync.Mutex
	calls []call
	fn    func(n int, p *tg.SendMessageParams) error
}

func (f *fakeAPI) SendMessage(ctx context.Context, p *tg.SendMessageParams) (*models.Message, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{chat: chatIDOf(p.ChatID), text: p.Text, at: f.clock.Now(), paid: p.AllowPaidBroadcast})
	n := len(f.calls)
	f.mu.Unlock()
	if f.fn != nil {
		if err := f.fn(n, p); err != nil {
			return nil, err
		}
	}
	return &models.Message{ID: 1000 + n}, nil
}

func (f *fakeAPI) all() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// rig is a sender with a fake clock and a fake API. One worker only: then the dispatcher
// and the sends run strictly one after another, which makes the timing exact.
type rig struct {
	t       *testing.T
	clock   *fakeClock
	api     *fakeAPI
	s       *Sender
	results chan Result
	stop    func()
}

func newRig(t *testing.T, o Options) *rig {
	t.Helper()
	clock := &fakeClock{t: start}
	api := &fakeAPI{clock: clock}
	o.Now = clock.Now
	o.Loc = time.UTC
	if o.Workers == 0 {
		o.Workers = 1
	}
	s := New(api, o)
	// Waiting = moving the fake clock forward.
	s.sleep = func(ctx context.Context, d time.Duration, _ <-chan struct{}) { clock.Advance(d) }
	return &rig{t: t, clock: clock, api: api, s: s, results: make(chan Result, 1000)}
}

// msg builds a message to a chat. Its result lands in r.results.
func (r *rig) msg(chat int64, text string, prio Priority) Message {
	return Message{
		Params: &tg.SendMessageParams{ChatID: chat, Text: text},
		Prio:   prio,
		OnDone: func(res Result) { r.results <- res },
	}
}

func (r *rig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.s.Run(ctx); close(done) }()
	r.stop = func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			r.t.Error("Run did not stop")
		}
	}
	r.t.Cleanup(r.stop)
}

// wait collects n results (or fails after 5 real seconds: the fake clock makes everything instant).
func (r *rig) wait(n int) []Result {
	r.t.Helper()
	var out []Result
	for len(out) < n {
		select {
		case res := <-r.results:
			out = append(out, res)
		case <-time.After(5 * time.Second):
			r.t.Fatalf("only %d of %d results arrived", len(out), n)
		}
	}
	return out
}

func texts(cs []call) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.text)
	}
	return out
}

func TestInteractiveGoesBeforeBulk(t *testing.T) {
	r := newRig(t, Options{})
	for i := 0; i < 3; i++ {
		r.s.Enqueue(r.msg(int64(10+i), fmt.Sprintf("bulk%d", i), Bulk))
	}
	r.s.Enqueue(r.msg(20, "inter0", Interactive))
	r.s.Enqueue(r.msg(21, "inter1", Interactive))
	r.run()
	r.wait(5)
	got := texts(r.api.all())
	want := []string{"inter0", "inter1", "bulk0", "bulk1", "bulk2"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestOverallRate(t *testing.T) {
	r := newRig(t, Options{Rate: 50})
	for i := 0; i < 100; i++ {
		r.s.Enqueue(r.msg(int64(1000+i), "x", Bulk)) // 100 different chats: only the global rate matters
	}
	r.run()
	r.wait(100)
	calls := r.api.all()
	elapsed := calls[len(calls)-1].at.Sub(calls[0].at)
	// 100 messages at 50 per second: 99 gaps of 20 ms.
	if elapsed < 1980*time.Millisecond || elapsed > 2100*time.Millisecond {
		t.Fatalf("100 messages took %v of fake time, want about 2s", elapsed)
	}
	for i := 1; i < len(calls); i++ {
		if calls[i].at.Sub(calls[i-1].at) < 20*time.Millisecond {
			t.Fatalf("messages %d and %d are closer than 20 ms", i-1, i)
		}
	}
}

func TestPerChatGapDoesNotBlockOtherChats(t *testing.T) {
	r := newRig(t, Options{})
	// Chat 1 has three messages in a row; chat 2 and 3 come behind them in the queue.
	r.s.Enqueue(r.msg(1, "a1", Bulk))
	r.s.Enqueue(r.msg(1, "a2", Bulk))
	r.s.Enqueue(r.msg(1, "a3", Bulk))
	r.s.Enqueue(r.msg(2, "b1", Bulk))
	r.s.Enqueue(r.msg(3, "c1", Bulk))
	r.run()
	r.wait(5)
	calls := r.api.all()
	byText := map[string]time.Duration{}
	for _, c := range calls {
		byText[c.text] = c.at.Sub(start)
	}
	// The other chats are served right after the first message, not after chat 1's second one.
	if byText["b1"] > 100*time.Millisecond || byText["c1"] > 100*time.Millisecond {
		t.Fatalf("other chats had to wait: %v", byText)
	}
	// Chat 1 gets at most one message per second, in order.
	if byText["a2"] < time.Second || byText["a3"] < 2*time.Second || byText["a2"] > byText["a3"] {
		t.Fatalf("chat 1 gaps wrong: %v", byText)
	}
}

func TestGroupLimitPerMinute(t *testing.T) {
	// A 10 ms per-chat gap so that only the per-minute rule matters here.
	r := newRig(t, Options{Rate: 1000, PerChatGap: 10 * time.Millisecond, GroupPerMin: 20})
	for i := 0; i < 25; i++ {
		r.s.Enqueue(r.msg(-100123, fmt.Sprintf("g%d", i), Bulk))
	}
	// A private chat is not slowed down by the group.
	r.s.Enqueue(r.msg(5, "private", Bulk))
	r.run()
	r.wait(26)
	var group []call
	var priv call
	for _, c := range r.api.all() {
		if c.chat < 0 {
			group = append(group, c)
		} else {
			priv = c
		}
	}
	if len(group) != 25 {
		t.Fatalf("%d group messages sent", len(group))
	}
	if first20 := group[19].at.Sub(group[0].at); first20 > 2*time.Second {
		t.Fatalf("the first 20 should go out quickly, took %v", first20)
	}
	if d := group[20].at.Sub(group[0].at); d < time.Minute {
		t.Fatalf("21st message came %v after the first, want >= 1 minute", d)
	}
	// In every sliding minute there are at most 20.
	for i := 20; i < len(group); i++ {
		if group[i].at.Sub(group[i-20].at) < time.Minute {
			t.Fatalf("more than 20 messages within a minute at %d", i)
		}
	}
	if priv.at.Sub(start) > time.Second {
		t.Fatalf("private chat was held back: %v", priv.at.Sub(start))
	}
}

func TestRateLimited429PausesEverything(t *testing.T) {
	counted := map[string]int{}
	var cmu sync.Mutex
	r := newRig(t, Options{OnCount: func(k string) { cmu.Lock(); counted[k]++; cmu.Unlock() }})
	r.api.fn = func(n int, p *tg.SendMessageParams) error {
		if n == 1 {
			return &tg.TooManyRequestsError{Message: "too many requests", RetryAfter: 5}
		}
		return nil
	}
	r.s.Enqueue(r.msg(1, "first", Bulk))
	r.s.Enqueue(r.msg(2, "second", Bulk))
	r.run()
	res := r.wait(2)
	for _, x := range res {
		if x.Err != nil {
			t.Fatalf("a 429 must not fail the message: %v", x.Err)
		}
	}
	calls := r.api.all()
	if len(calls) != 3 {
		t.Fatalf("%d API calls, want 3 (one rejected, then both)", len(calls))
	}
	// Nothing at all (not even the OTHER chat's message) before the 5 s are over.
	for _, c := range calls[1:] {
		if c.at.Sub(calls[0].at) < 5*time.Second {
			t.Fatalf("a message was sent only %v after the 429", c.at.Sub(calls[0].at))
		}
	}
	// The rejected message is still the first one afterwards (it was not pushed to the back).
	if calls[1].text != "first" {
		t.Fatalf("after the pause %q went first, want the rejected one", calls[1].text)
	}
	st := r.s.Stats()
	if st.RateLimitedToday != 1 || st.SentToday != 2 || st.FailedToday != 0 {
		t.Fatalf("stats = %+v", st)
	}
	cmu.Lock()
	defer cmu.Unlock()
	if counted["tg_429"] != 1 {
		t.Fatalf("counts = %v", counted)
	}
}

func TestPausedIsReported(t *testing.T) {
	r := newRig(t, Options{})
	r.s.mu.Lock()
	r.s.pausedUntil = start.Add(time.Minute)
	r.s.mu.Unlock()
	if !r.s.Stats().Paused {
		t.Fatal("Paused should be true during a pause")
	}
	r.clock.Advance(2 * time.Minute)
	if r.s.Stats().Paused {
		t.Fatal("Paused should end with the pause")
	}
}

func TestForbiddenCallsCallbackOnceAndIsNotRetried(t *testing.T) {
	var forbidden []int64
	var mu sync.Mutex
	r := newRig(t, Options{
		OnForbidden: func(id int64) { mu.Lock(); forbidden = append(forbidden, id); mu.Unlock() },
	})
	r.api.fn = func(n int, p *tg.SendMessageParams) error {
		return fmt.Errorf("%w, Forbidden: bot was blocked by the user", tg.ErrorForbidden)
	}
	r.s.Enqueue(r.msg(77, "hi", Bulk))
	r.run()
	res := r.wait(1)[0]
	if !res.Forbidden || !errors.Is(res.Err, tg.ErrorForbidden) {
		t.Fatalf("result = %+v", res)
	}
	r.stop()
	mu.Lock()
	defer mu.Unlock()
	if len(forbidden) != 1 || forbidden[0] != 77 {
		t.Fatalf("OnForbidden calls = %v", forbidden)
	}
	if n := len(r.api.all()); n != 1 {
		t.Fatalf("a 403 was retried: %d calls", n)
	}
	if st := r.s.Stats(); st.FailedToday != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestBulkRetriesThenSucceeds(t *testing.T) {
	r := newRig(t, Options{})
	r.api.fn = func(n int, p *tg.SendMessageParams) error {
		if n <= 2 {
			return errors.New("network down")
		}
		return nil
	}
	r.s.Enqueue(r.msg(1, "x", Bulk))
	r.run()
	res := r.wait(1)[0]
	if res.Err != nil || res.MessageID == 0 {
		t.Fatalf("result = %+v", res)
	}
	calls := r.api.all()
	if len(calls) != 3 {
		t.Fatalf("%d calls, want 3", len(calls))
	}
	// Backoff: 2 s, then 6 s.
	if d := calls[1].at.Sub(calls[0].at); d < 2*time.Second {
		t.Fatalf("first retry after %v", d)
	}
	if d := calls[2].at.Sub(calls[1].at); d < 6*time.Second {
		t.Fatalf("second retry after %v", d)
	}
}

func TestBulkGivesUpAfterThreeRetries(t *testing.T) {
	r := newRig(t, Options{})
	boom := errors.New("server error")
	r.api.fn = func(n int, p *tg.SendMessageParams) error { return boom }
	r.s.Enqueue(r.msg(1, "x", Bulk))
	r.run()
	res := r.wait(1)[0]
	if !errors.Is(res.Err, boom) || res.Forbidden {
		t.Fatalf("result = %+v", res)
	}
	if n := len(r.api.all()); n != 4 {
		t.Fatalf("%d calls, want 1 + 3 retries", n)
	}
	if st := r.s.Stats(); st.FailedToday != 1 || st.SentToday != 0 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestNoRetryForInteractiveOrPermanentErrors(t *testing.T) {
	r := newRig(t, Options{})
	r.api.fn = func(n int, p *tg.SendMessageParams) error {
		if p.Text == "perm" {
			return fmt.Errorf("%w, chat not found", tg.ErrorBadRequest)
		}
		return errors.New("network down")
	}
	r.s.Enqueue(r.msg(1, "inter", Interactive))
	r.s.Enqueue(r.msg(2, "perm", Bulk))
	r.run()
	for _, res := range r.wait(2) {
		if res.Err == nil {
			t.Fatal("expected errors")
		}
	}
	if n := len(r.api.all()); n != 2 {
		t.Fatalf("%d calls, want 2 (no retries)", n)
	}
}

func TestStatsDelayWindowAndPeak(t *testing.T) {
	r := newRig(t, Options{Rate: 25}) // 40 ms between messages
	windowEnd := start.Add(200 * time.Millisecond)
	for i := 0; i < 20; i++ {
		m := r.msg(int64(100+i), "r", Bulk)
		m.PlannedAt = start.Add(-time.Duration(i) * time.Second) // message i is i seconds late at least
		m.WindowEnd = windowEnd
		r.s.Enqueue(m)
	}
	r.clock.Advance(time.Second) // they were enqueued a second ago
	r.s.mu.Lock()
	for _, it := range r.s.lanes[Bulk].ready {
		it.enqueuedAt = start
	}
	r.s.mu.Unlock()
	if st := r.s.Stats(); st.QueueLen != 20 || st.BulkLen != 20 || st.OldestAge != time.Second {
		t.Fatalf("before sending: %+v", st)
	}
	r.run()
	r.wait(20)
	st := r.s.Stats()
	if st.SentToday != 20 || st.QueueLen != 0 || st.OldestAge != 0 {
		t.Fatalf("stats = %+v", st)
	}
	// Sent at 1.00 s + k*40 ms after the planned slot minus k seconds: delays are about 1..20 s.
	// Nearest-rank p95 of 20 samples is the 19th smallest, roughly 19 s.
	if st.P95Delay < 18*time.Second || st.P95Delay > 20*time.Second {
		t.Fatalf("p95 = %v, want about 19s", st.P95Delay)
	}
	// Window ended 200 ms after start; sends began at start+1s, so every one is outside.
	if st.OutsideWindow != 20 {
		t.Fatalf("outside window = %d, want 20", st.OutsideWindow)
	}
	if st.PeakPerMinute != 20 {
		t.Fatalf("peak = %d, want 20", st.PeakPerMinute)
	}
}

func TestOutsideWindowOnlyCountsLateOnes(t *testing.T) {
	r := newRig(t, Options{Rate: 25})
	windowEnd := start.Add(200 * time.Millisecond)
	for i := 0; i < 20; i++ {
		m := r.msg(int64(100+i), "r", Bulk)
		m.WindowEnd = windowEnd
		r.s.Enqueue(m)
	}
	r.s.Enqueue(Message{Params: &tg.SendMessageParams{ChatID: int64(999), Text: "no window"}, Prio: Bulk, OnDone: func(Result) {}})
	r.run()
	r.wait(20)
	// Sends happen at start + k*40 ms: k = 0..5 are at or before 200 ms, k = 6..19 are late.
	// (The 21st has no window and does not count.)
	deadline := time.Now().Add(5 * time.Second)
	for r.s.Stats().SentToday < 21 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := r.s.Stats().OutsideWindow; got != 14 {
		t.Fatalf("outside window = %d, want 14", got)
	}
}

func TestStatsResetAtMidnight(t *testing.T) {
	r := newRig(t, Options{})
	r.s.Enqueue(r.msg(1, "x", Bulk))
	r.run()
	r.wait(1)
	if r.s.Stats().SentToday != 1 {
		t.Fatal("expected 1")
	}
	r.clock.Advance(24 * time.Hour)
	if st := r.s.Stats(); st.SentToday != 0 || st.PeakPerMinute != 0 {
		t.Fatalf("counters not reset on a new day: %+v", st)
	}
}

func TestQueueLimit(t *testing.T) {
	r := newRig(t, Options{QueueLimit: 3})
	for i := 0; i < 3; i++ {
		if !r.s.Enqueue(r.msg(int64(i+1), "b", Bulk)) {
			t.Fatalf("enqueue %d refused too early", i)
		}
	}
	if r.s.Enqueue(r.msg(9, "b", Bulk)) {
		t.Fatal("the 4th bulk message must be refused")
	}
	// Bulk being full must not lock out people pressing buttons.
	if !r.s.Enqueue(r.msg(10, "i", Interactive)) {
		t.Fatal("interactive message refused although only bulk is full")
	}
	if r.s.Enqueue(Message{}) {
		t.Fatal("a message without parameters must be refused")
	}
}

func TestSendReturnsMessageID(t *testing.T) {
	r := newRig(t, Options{})
	r.run()
	res := r.s.Send(context.Background(), Message{Params: &tg.SendMessageParams{ChatID: int64(5), Text: "hi"}})
	if res.Err != nil || res.MessageID != 1001 || res.SentAt.IsZero() {
		t.Fatalf("result = %+v", res)
	}
}

func TestSendWithCancelledContextDropsMessage(t *testing.T) {
	r := newRig(t, Options{})
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan Result, 1)
	go func() {
		got <- r.s.Send(ctx, Message{Params: &tg.SendMessageParams{ChatID: int64(5), Text: "late"}})
	}()
	// Wait until it is queued, then cancel before the sender runs.
	for r.s.Stats().QueueLen == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if res := <-got; !errors.Is(res.Err, context.Canceled) {
		t.Fatalf("result = %+v", res)
	}
	r.run()
	// Give the dispatcher the chance to meet (and drop) the cancelled message.
	r.s.Enqueue(r.msg(6, "after", Interactive))
	r.wait(1)
	for _, c := range r.api.all() {
		if c.text == "late" {
			t.Fatal("a message whose caller gave up was still sent")
		}
	}
}

func TestPaidBroadcastOnlyOnBulk(t *testing.T) {
	r := newRig(t, Options{AllowPaidBroadcast: true})
	bulk := r.msg(1, "bulk", Bulk)
	r.s.Enqueue(bulk)
	r.s.Enqueue(r.msg(2, "inter", Interactive))
	r.run()
	r.wait(2)
	for _, c := range r.api.all() {
		if want := c.text == "bulk"; c.paid != want {
			t.Fatalf("%s: allow_paid_broadcast = %v, want %v", c.text, c.paid, want)
		}
	}
	if bulk.Params.AllowPaidBroadcast {
		t.Fatal("the caller's params were modified")
	}

	r2 := newRig(t, Options{})
	r2.s.Enqueue(r2.msg(1, "bulk", Bulk))
	r2.run()
	r2.wait(1)
	if r2.api.all()[0].paid {
		t.Fatal("paid broadcast must be off by default")
	}
}

// With several workers, sends really overlap (a slow Telegram call must not stall the rest).
func TestWorkersSendInParallel(t *testing.T) {
	clock := &fakeClock{t: start}
	var mu sync.Mutex
	inFlight, maxInFlight := 0, 0
	release := make(chan struct{})
	api := &blockingAPI{
		fn: func() {
			mu.Lock()
			inFlight++
			if inFlight > maxInFlight {
				maxInFlight = inFlight
			}
			mu.Unlock()
			<-release
			mu.Lock()
			inFlight--
			mu.Unlock()
		},
	}
	s := New(api, Options{Workers: 4, Rate: 1000, Now: clock.Now, Loc: time.UTC})
	s.sleep = func(ctx context.Context, d time.Duration, _ <-chan struct{}) { clock.Advance(d) }
	results := make(chan Result, 10)
	for i := 0; i < 10; i++ {
		s.Enqueue(Message{Params: &tg.SendMessageParams{ChatID: int64(i + 1), Text: "x"}, Prio: Bulk, OnDone: func(r Result) { results <- r }})
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := inFlight
		mu.Unlock()
		if n == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d sends in flight, want 4", n)
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	for i := 0; i < 10; i++ {
		select {
		case <-results:
		case <-time.After(5 * time.Second):
			t.Fatal("results missing")
		}
	}
	mu.Lock()
	if maxInFlight != 4 {
		t.Errorf("max in flight = %d, want exactly the 4 workers", maxInFlight)
	}
	mu.Unlock()
	cancel()
	<-done
}

type blockingAPI struct{ fn func() }

func (b *blockingAPI) SendMessage(ctx context.Context, p *tg.SendMessageParams) (*models.Message, error) {
	b.fn()
	return &models.Message{ID: 1}, nil
}

func TestShutdownReportsQueuedMessagesAndLeaksNothing(t *testing.T) {
	before := runtime.NumGoroutine()

	r := newRig(t, Options{})
	r.api.fn = func(n int, p *tg.SendMessageParams) error { return nil }
	// Two messages to the same chat: the second one has to wait a second, so it is still
	// queued when we stop. Nobody calls Run's sleep forward: stop it right after the first.
	r.s.Enqueue(r.msg(1, "one", Bulk))
	r.s.Enqueue(r.msg(1, "two", Bulk))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.s.sleep = func(ctx context.Context, d time.Duration, _ <-chan struct{}) {
		// Instead of advancing time: stop the sender at the first wait.
		cancel()
		<-ctx.Done()
	}
	go func() { r.s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	res := r.wait(2)
	var sent, stopped int
	for _, x := range res {
		switch {
		case x.Err == nil:
			sent++
		case errors.Is(x.Err, ErrStopped):
			stopped++
		}
	}
	if sent != 1 || stopped != 1 {
		t.Fatalf("sent=%d stopped=%d, want 1 and 1", sent, stopped)
	}
	if r.s.Enqueue(r.msg(2, "late", Bulk)) {
		t.Fatal("Enqueue must refuse after shutdown")
	}
	if res := r.s.Send(context.Background(), Message{Params: &tg.SendMessageParams{ChatID: int64(3)}}); !errors.Is(res.Err, ErrStopped) {
		t.Fatalf("Send after shutdown = %+v", res)
	}

	// No goroutine of ours may be left behind (give the runtime a moment to retire them).
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines: %d before, %d after shutdown", before, n)
	}
}

func TestIdleSenderStopsOnCancel(t *testing.T) {
	r := newRig(t, Options{})
	r.run()
	time.Sleep(10 * time.Millisecond)
	r.stop() // fails the test itself if Run hangs
}

func TestMaxPerMinuteTracksBusiestMinute(t *testing.T) {
	r := newRig(t, Options{Rate: 1000})
	for i := 0; i < 5; i++ {
		r.s.Enqueue(r.msg(int64(i+1), "a", Bulk))
	}
	r.run()
	r.wait(5)
	r.clock.Advance(time.Minute)
	for i := 0; i < 3; i++ {
		r.s.Enqueue(r.msg(int64(i+10), "b", Bulk))
	}
	r.wait(3)
	if st := r.s.Stats(); st.PeakPerMinute != 5 || st.SentToday != 8 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestQueueDepthCountsWaitingMessages(t *testing.T) {
	r := newRig(t, Options{})
	if n, oldest := r.s.QueueDepth(); n != 0 || oldest != 0 {
		t.Fatalf("empty queue = %d, %v", n, oldest)
	}
	// Not running yet: everything stays queued.
	r.s.Enqueue(r.msg(1, "a", Bulk))
	r.clock.Advance(3 * time.Minute)
	r.s.Enqueue(r.msg(2, "b", Bulk))
	r.s.Enqueue(r.msg(3, "c", Interactive))
	n, oldest := r.s.QueueDepth()
	if n != 3 || oldest != 3*time.Minute {
		t.Errorf("queue depth = %d, oldest %v, want 3 and 3m", n, oldest)
	}
}
