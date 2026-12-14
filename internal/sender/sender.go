// Package sender is the one door through which every outgoing Telegram message passes
// (PLAN.md §6).
//
// Why a queue at all: Telegram allows roughly 30 messages per second for a bot, 1 per
// second into the same chat and 20 per minute into the same group. Exceeding that gives
// "429 too many requests" errors, and repeated ones can get a bot throttled. The queue
// makes sure we stay below the limits even if thousands of reminders are due in the same
// minute, and it makes sure that a user pressing a button is never stuck behind them:
//
//   - Interactive messages (menus, wizard steps) always go before
//   - Bulk messages (reminders, follow-ups).
//
// How it works in short: ONE dispatcher goroutine decides what is sent next and when
// (pacing, per-chat gaps, pauses), and hands each message to one of a few concurrent
// senders. All decisions are made by the dispatcher, so the rules cannot be broken by a
// race between workers.
package sender

import (
	"container/heap"
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	tg "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// API is the one Telegram method the queue needs. *tg.Bot satisfies it; tests use a fake.
type API interface {
	SendMessage(ctx context.Context, p *tg.SendMessageParams) (*models.Message, error)
}

// Priority decides who goes first.
type Priority int

const (
	Interactive Priority = iota // a person is waiting for the answer
	Bulk                        // reminders: may wait a little, and are retried on errors
)

// Errors a caller may see in Result.Err.
var (
	ErrQueueFull = errors.New("send queue is full")
	// ErrStopped means the sender shut down before the message was sent. For a queued message
	// it is delivered to OnDone, so that the owner can undo "already sent" bookkeeping.
	ErrStopped = errors.New("sender stopped")
)

// Message is one sendMessage call plus what the queue should know about it.
type Message struct {
	Params    *tg.SendMessageParams // Params.ChatID is the target
	Prio      Priority
	PlannedAt time.Time    // reminders: the planned slot, to measure how late we were. Zero for interactive.
	WindowEnd time.Time    // zero = no window; sending after this moment counts as "outside window"
	OnDone    func(Result) // optional; called exactly once, from a sender goroutine
}

// Result is the outcome of one message.
type Result struct {
	MessageID int
	Err       error
	SentAt    time.Time
	Forbidden bool // the chat cannot be reached (user blocked the bot / bot removed)
}

// Options tune the queue. Zero values mean the defaults noted below.
type Options struct {
	Rate        float64       // messages per second overall (default 25; Telegram's limit is ~30)
	PerChatGap  time.Duration // minimum time between two messages to one chat (default 1s)
	GroupPerMin int           // messages per minute into one group, i.e. chat id < 0 (default 20)
	Workers     int           // sends in flight at the same time (default 8)
	QueueLimit  int           // waiting messages per priority; Enqueue says false beyond (default 100000)

	// Now is the clock (default time.Now). Tests pass a fake one.
	Now func() time.Time
	// Loc decides when "today" starts for the daily statistics (default time.Local).
	Loc *time.Location

	// OnForbidden is called when Telegram answers 403 for a chat: the owner marks the chat
	// inactive. Called from a sender goroutine, so it must be quick and must not call
	// back into the Sender.
	OnForbidden func(chatID int64)
	// OnCount is called with "tg_429" or "tg_403" for each such answer, for stats_daily.
	OnCount func(key string)

	// AllowPaidBroadcast sets Telegram's allow_paid_broadcast on Bulk messages: the last-resort
	// switch from PLAN.md §5.1, which lifts the limit to 1000 msg/s at a price per message.
	// Interactive messages never get it.
	AllowPaidBroadcast bool

	// RetryBase is the first wait before a Bulk message is retried after a network or server
	// error; it triples each time (default 2s: 2s, 6s, 18s).
	RetryBase time.Duration
}

const (
	maxRetries     = 3                      // retries of a Bulk message after "other" errors
	max429Requeues = 10                     // a message that keeps hitting 429 is given up after this
	pauseMargin    = 200 * time.Millisecond // added to Telegram's retry_after
	sendTimeout    = 15 * time.Second       // one API call; also bounds how long shutdown can wait
	maxDelaySample = 4096                   // size of the ring used for the p95 delay
)

// item is a message while it lives in the queue.
type item struct {
	m          Message
	ctx        context.Context // set by Send: a cancelled caller means "don't bother"
	chatID     int64
	seq        uint64 // enqueue order: older first within a priority
	enqueuedAt time.Time
	readyAt    time.Time // while delayed: when it may be looked at again
	retries    int
	requeues   int // 429 pauses survived
}

// seqHeap keeps the messages that can be tried now, oldest first.
type seqHeap []*item

func (h seqHeap) Len() int           { return len(h) }
func (h seqHeap) Less(i, j int) bool { return h[i].seq < h[j].seq }
func (h seqHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *seqHeap) Push(x any)        { *h = append(*h, x.(*item)) }
func (h *seqHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return it
}

// timeHeap keeps the messages that have to wait (their chat is not allowed yet, or a
// retry backoff runs), the soonest first.
type timeHeap []*item

func (h timeHeap) Len() int { return len(h) }
func (h timeHeap) Less(i, j int) bool {
	if !h[i].readyAt.Equal(h[j].readyAt) {
		return h[i].readyAt.Before(h[j].readyAt)
	}
	return h[i].seq < h[j].seq
}
func (h timeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *timeHeap) Push(x any)   { *h = append(*h, x.(*item)) }
func (h *timeHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	*h = old[:n-1]
	return it
}

// lane is the waiting line of one priority. A message that is not allowed yet (its chat
// was served a moment ago) is moved from ready to delayed, so it never blocks messages for
// OTHER chats behind it.
type lane struct {
	ready   seqHeap
	delayed timeHeap
}

func (l *lane) len() int { return len(l.ready) + len(l.delayed) }

// QueueDepth is how many messages wait and how long the oldest has waited (for the status page).
func (s *Sender) QueueDepth() (n int, oldest time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	var first time.Time
	note := func(it *item) {
		if first.IsZero() || it.enqueuedAt.Before(first) {
			first = it.enqueuedAt
		}
	}
	for i := range s.lanes {
		n += s.lanes[i].len()
		for _, it := range s.lanes[i].ready {
			note(it)
		}
		for _, it := range s.lanes[i].delayed {
			note(it)
		}
	}
	if !first.IsZero() {
		oldest = now.Sub(first)
	}
	return n, oldest
}

// Sender is the queue. Create it with New and start it with Run.
type Sender struct {
	api      API
	o        Options
	interval time.Duration // time between two sends = 1 / Rate

	// sleep waits for d, but returns early when ctx ends or wake fires. A field (not a
	// plain call) so that tests can replace real waiting by moving a fake clock.
	sleep func(ctx context.Context, d time.Duration, wake <-chan struct{})
	wake  chan struct{} // "something changed": buffered with room for one, so no wake-up is lost
	sem   chan struct{} // one token per sender in flight
	wg    sync.WaitGroup
	done  chan struct{} // closed when Run has finished

	mu          sync.Mutex // guards everything below
	started     bool
	closed      bool
	seq         uint64
	lanes       [2]lane
	nextSlot    time.Time // pacing: earliest moment of the next send
	pausedUntil time.Time // after a 429
	lastSend    map[int64]time.Time
	groupSent   map[int64][]time.Time // send times of the last minute, per group
	lastPrune   time.Time

	// Today's statistics.
	day         string
	sentToday   int
	failedToday int
	outside     int
	limited     int
	minuteKey   int64 // Unix minute of curMinute
	curMinute   int
	peak        int
	delays      []time.Duration // ring of recent delays
	delayNext   int
}

// New creates a sender. Nothing happens until Run is called.
func New(api API, o Options) *Sender {
	if o.Rate <= 0 {
		o.Rate = 25
	}
	if o.PerChatGap <= 0 {
		o.PerChatGap = time.Second
	}
	if o.GroupPerMin <= 0 {
		o.GroupPerMin = 20
	}
	if o.Workers <= 0 {
		o.Workers = 8
	}
	if o.QueueLimit <= 0 {
		o.QueueLimit = 100000
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Loc == nil {
		o.Loc = time.Local
	}
	if o.RetryBase <= 0 {
		o.RetryBase = 2 * time.Second
	}
	return &Sender{
		api:       api,
		o:         o,
		interval:  time.Duration(float64(time.Second) / o.Rate),
		sleep:     realSleep,
		wake:      make(chan struct{}, 1),
		sem:       make(chan struct{}, o.Workers),
		done:      make(chan struct{}),
		lastSend:  map[int64]time.Time{},
		groupSent: map[int64][]time.Time{},
	}
}

func realSleep(ctx context.Context, d time.Duration, wake <-chan struct{}) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-wake:
	case <-ctx.Done():
	}
}

// Enqueue adds a message without waiting. It says false if the queue of that priority is
// full, the sender has stopped, or the message has no parameters.
func (s *Sender) Enqueue(m Message) bool {
	return s.enqueue(m, nil) == nil
}

// Send enqueues a message and waits for its outcome. Meant for interactive messages whose
// message id the caller needs (to edit it later). If ctx ends first, the message is
// dropped from the queue as soon as the dispatcher meets it.
func (s *Sender) Send(ctx context.Context, m Message) Result {
	out := make(chan Result, 1) // room for the one result, so the sender never blocks on us
	user := m.OnDone
	m.OnDone = func(r Result) {
		if user != nil {
			user(r)
		}
		out <- r
	}
	if err := s.enqueue(m, ctx); err != nil {
		return Result{Err: err}
	}
	select {
	case r := <-out:
		return r
	case <-ctx.Done():
		return Result{Err: ctx.Err()}
	}
}

func (s *Sender) enqueue(m Message, ctx context.Context) error {
	if m.Params == nil {
		return errors.New("message without parameters")
	}
	if m.Prio != Interactive {
		m.Prio = Bulk
	}
	now := s.o.Now()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrStopped
	}
	l := &s.lanes[m.Prio]
	if l.len() >= s.o.QueueLimit {
		s.mu.Unlock()
		return ErrQueueFull
	}
	s.seq++
	heap.Push(&l.ready, &item{m: m, ctx: ctx, chatID: chatIDOf(m.Params.ChatID), seq: s.seq, enqueuedAt: now})
	s.mu.Unlock()
	s.signal()
	return nil
}

// signal wakes the dispatcher. If a wake-up is already pending, that one is enough.
func (s *Sender) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// chatIDOf reads the chat id out of Params.ChatID, which the library declares as "any".
// Names like "@channel" give 0, which counts as "not a group".
func chatIDOf(v any) int64 {
	switch id := v.(type) {
	case int64:
		return id
	case int:
		return int64(id)
	case int32:
		return int64(id)
	}
	return 0
}

// Run is the dispatcher loop. It blocks until ctx ends. On the way out it waits for the sends
// already under way, and tells the owner of every message still waiting that it was
// not sent (ErrStopped). It sends nothing more.
func (s *Sender) Run(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	defer s.shutdown()

	for {
		// Reserve a sender BEFORE choosing a message: the choice is then made as late as
		// possible, so an interactive message arriving meanwhile still goes first.
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		if ctx.Err() != nil {
			<-s.sem
			return
		}
		it, wait, dropped := s.next()
		for _, d := range dropped {
			s.finishDropped(d)
		}
		if it != nil {
			s.wg.Add(1)
			go s.deliver(ctx, it)
			continue
		}
		<-s.sem
		if wait < 0 { // queue empty: sleep until something is enqueued
			select {
			case <-s.wake:
			case <-ctx.Done():
				return
			}
			continue
		}
		s.sleep(ctx, wait, s.wake)
	}
}

// next picks the message to send now, or says how long to wait (-1 = until something
// changes). Messages whose chat is not allowed yet are moved to the delayed heap.
func (s *Sender) next() (it *item, wait time.Duration, dropped []*item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.o.Now()
	s.rollDay(now)

	if s.lanes[Interactive].len()+s.lanes[Bulk].len() == 0 {
		return nil, -1, nil
	}
	if now.Before(s.pausedUntil) {
		return nil, s.pausedUntil.Sub(now), nil
	}
	if now.Before(s.nextSlot) {
		return nil, s.nextSlot.Sub(now), nil
	}

	for p := range s.lanes {
		l := &s.lanes[p]
		// Delayed messages whose time has come are older than anything new: they compete
		// again, and the sequence number keeps them at the front.
		for len(l.delayed) > 0 && !l.delayed[0].readyAt.After(now) {
			heap.Push(&l.ready, heap.Pop(&l.delayed))
		}
		for len(l.ready) > 0 {
			c := heap.Pop(&l.ready).(*item)
			if c.ctx != nil && c.ctx.Err() != nil {
				dropped = append(dropped, c)
				continue
			}
			if at := s.chatReadyAt(c.chatID, now); at.After(now) {
				c.readyAt = at
				heap.Push(&l.delayed, c)
				continue
			}
			s.markSent(c.chatID, now)
			s.nextSlot = now.Add(s.interval)
			return c, 0, dropped
		}
	}

	// Nothing may go right now: sleep until the first delayed message is due.
	var earliest time.Time
	for p := range s.lanes {
		if d := s.lanes[p].delayed; len(d) > 0 && (earliest.IsZero() || d[0].readyAt.Before(earliest)) {
			earliest = d[0].readyAt
		}
	}
	if earliest.IsZero() {
		return nil, -1, dropped
	}
	return nil, earliest.Sub(now), dropped
}

// chatReadyAt says when a chat may next receive a message (a time <= now means: now).
func (s *Sender) chatReadyAt(chatID int64, now time.Time) time.Time {
	at := now
	if last, ok := s.lastSend[chatID]; ok {
		if t := last.Add(s.o.PerChatGap); t.After(at) {
			at = t
		}
	}
	if chatID < 0 {
		h := s.groupSent[chatID]
		// Forget sends that are more than a minute old: they no longer count.
		i := 0
		for i < len(h) && !h[i].After(now.Add(-time.Minute)) {
			i++
		}
		if i > 0 {
			h = h[i:]
			if len(h) == 0 {
				delete(s.groupSent, chatID)
			} else {
				s.groupSent[chatID] = h
			}
		}
		if len(h) >= s.o.GroupPerMin {
			// The message that makes room is the one GroupPerMin places back.
			if t := h[len(h)-s.o.GroupPerMin].Add(time.Minute); t.After(at) {
				at = t
			}
		}
	}
	return at
}

// markSent records a send for the per-chat rules, and now and then forgets chats that have
// been quiet for a while, so these maps cannot grow forever.
func (s *Sender) markSent(chatID int64, now time.Time) {
	s.lastSend[chatID] = now
	if chatID < 0 {
		s.groupSent[chatID] = append(s.groupSent[chatID], now)
	}
	if now.Sub(s.lastPrune) < time.Minute {
		return
	}
	s.lastPrune = now
	for id, t := range s.lastSend {
		if now.Sub(t) > s.o.PerChatGap {
			delete(s.lastSend, id)
		}
	}
	for id, h := range s.groupSent {
		if len(h) == 0 || !h[len(h)-1].After(now.Add(-time.Minute)) {
			delete(s.groupSent, id)
		}
	}
}

// finishDropped reports a message whose caller gave up (cancelled context).
func (s *Sender) finishDropped(it *item) {
	if it.m.OnDone != nil {
		it.m.OnDone(Result{Err: it.ctx.Err()})
	}
}

// deliver sends one message and decides what its outcome means. It runs in its own
// goroutine; the worker token is given back only at the very end, AFTER all bookkeeping
// (a pause after a 429, a requeue), so the dispatcher never acts on stale information.
func (s *Sender) deliver(runCtx context.Context, it *item) {
	defer func() {
		<-s.sem
		s.wg.Done()
	}()

	p := it.m.Params
	if s.o.AllowPaidBroadcast && it.m.Prio == Bulk {
		cp := *p // copy: the caller's struct stays untouched
		cp.AllowPaidBroadcast = true
		p = &cp
	}
	// Shutdown should not abort a send that is already under way (the user would lose the
	// reminder), so the call does not follow runCtx; the timeout bounds the wait.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(runCtx), sendTimeout)
	msg, err := s.api.SendMessage(callCtx, p)
	cancel()
	now := s.o.Now()

	if err == nil {
		res := Result{SentAt: now}
		if msg != nil {
			res.MessageID = msg.ID
		}
		s.recordSuccess(it, now)
		s.finish(it, res)
		return
	}

	var tooMany *tg.TooManyRequestsError
	switch {
	case errors.As(err, &tooMany):
		// Telegram says: stop. Everybody waits, not just this chat, because the limit is global.
		after := time.Duration(tooMany.RetryAfter) * time.Second
		if after <= 0 {
			after = time.Second
		}
		until := now.Add(after + pauseMargin)
		s.mu.Lock()
		s.rollDay(now)
		s.limited++
		if until.After(s.pausedUntil) {
			s.pausedUntil = until
		}
		s.mu.Unlock()
		s.count("tg_429")
		it.requeues++
		if it.requeues > max429Requeues {
			s.fail(it, Result{Err: err, SentAt: now})
			return
		}
		s.requeue(it, until)
		return

	case errors.Is(err, tg.ErrorForbidden):
		// The user blocked the bot or it was removed from the group. Not retried.
		s.count("tg_403")
		if s.o.OnForbidden != nil {
			s.o.OnForbidden(it.chatID)
		}
		s.fail(it, Result{Err: err, SentAt: now, Forbidden: true})
		return

	case runCtx.Err() != nil || isPermanent(err):
		s.fail(it, Result{Err: err, SentAt: now})
		return
	}

	// Anything else (network trouble, a 5xx from Telegram): worth another try for reminders.
	if it.m.Prio == Bulk && it.retries < maxRetries {
		wait := s.o.RetryBase
		for i := 0; i < it.retries; i++ {
			wait *= 3
		}
		it.retries++
		s.requeue(it, now.Add(wait))
		return
	}
	s.fail(it, Result{Err: err, SentAt: now})
}

// isPermanent recognises answers that will not change by trying again: bad request, wrong
// token, unknown chat, and "this group moved to a supergroup".
func isPermanent(err error) bool {
	var mig *tg.MigrateError
	return errors.Is(err, tg.ErrorBadRequest) || errors.Is(err, tg.ErrorUnauthorized) ||
		errors.Is(err, tg.ErrorNotFound) || errors.Is(err, tg.ErrorConflict) || errors.As(err, &mig)
}

func (s *Sender) count(key string) {
	if s.o.OnCount != nil {
		s.o.OnCount(key)
	}
}

func (s *Sender) requeue(it *item, at time.Time) {
	s.mu.Lock()
	it.readyAt = at
	heap.Push(&s.lanes[it.m.Prio].delayed, it)
	s.mu.Unlock()
	s.signal()
}

func (s *Sender) fail(it *item, res Result) {
	s.mu.Lock()
	s.rollDay(res.SentAt)
	s.failedToday++
	s.mu.Unlock()
	s.finish(it, res)
}

func (s *Sender) finish(it *item, res Result) {
	if it.m.OnDone != nil {
		it.m.OnDone(res)
	}
}

// shutdown runs when Run ends: no new messages, wait for those in flight, report the rest.
func (s *Sender) shutdown() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.wg.Wait()

	s.mu.Lock()
	var rest []*item
	for p := range s.lanes {
		l := &s.lanes[p]
		rest = append(rest, l.ready...)
		rest = append(rest, l.delayed...)
		l.ready, l.delayed = nil, nil
	}
	s.mu.Unlock()
	sort.Slice(rest, func(i, j int) bool { return rest[i].seq < rest[j].seq })
	for _, it := range rest {
		s.finish(it, Result{Err: ErrStopped})
	}
	close(s.done)
}
