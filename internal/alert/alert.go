// Package alert sends short push notifications to the owner's Telegram chat (PLAN.md §8.4).
// The status page is the main tool; this only makes a problem reach the owner's phone.
// Texts must never contain personal data: they only name a provider or a waste label.
package alert

import (
	"sync"
	"time"
)

// Alerter sends alerts to the chats in ADMIN_CHAT_IDS. A nil *Alerter, or one without chats,
// does nothing, so callers never need to check.
type Alerter struct {
	ids   []int64
	send  func(chatID int64, text string)
	now   func() time.Time
	every time.Duration

	mu   sync.Mutex
	last map[string]time.Time
}

// New makes an Alerter. send hands one message to the send queue. The same text is sent at most
// once per hour, so a provider that keeps failing does not fill the owner's phone.
func New(ids []int64, send func(chatID int64, text string), now func() time.Time) *Alerter {
	if now == nil {
		now = time.Now
	}
	return &Alerter{ids: ids, send: send, now: now, every: time.Hour, last: map[string]time.Time{}}
}

// Notify sends the text to every admin chat, unless the same text went out within the last hour.
func (a *Alerter) Notify(text string) {
	if a == nil || len(a.ids) == 0 || a.send == nil {
		return
	}
	a.mu.Lock()
	now := a.now()
	if t, ok := a.last[text]; ok && now.Sub(t) < a.every {
		a.mu.Unlock()
		return
	}
	a.last[text] = now
	// Forget old texts, so the map stays small.
	for k, t := range a.last {
		if now.Sub(t) >= a.every {
			delete(a.last, k)
		}
	}
	a.mu.Unlock()
	for _, id := range a.ids {
		a.send(id, text)
	}
}
