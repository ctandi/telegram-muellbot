// Package health keeps track of whether the bot is working, for the status
// page and the Docker health check.
//
// Everything here lives in memory: it describes the running process, so there
// is nothing worth saving across restarts.
package health

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// How old a signal may be before the matching check turns red.
const (
	// The bot asks Telegram "getMe" every minute. A quiet bot receives no
	// updates at all, so "time of the last update" would be a false alarm:
	// this active check is the real proof that the connection works.
	telegramCheckMaxAge = 3 * time.Minute
	// Errors from the polling loop (network down, Telegram unreachable) make the check red for this long.
	telegramPollErrorWindow = 2 * time.Minute
	// A heartbeat of the scheduler (in M0: a plain ticker) every 30 s.
	schedulerMaxAge = 2 * time.Minute
)

// Health collects the live signals. All methods are safe to call from several goroutines.
type Health struct {
	now func() time.Time // replaceable in tests

	mu           sync.Mutex
	started      time.Time
	tgCheckAt    time.Time // time of the last getMe attempt
	tgCheckErr   string    // empty = that attempt worked
	tgPollErrAt  time.Time // time of the last polling error
	lastTick     time.Time
	tgEverTested bool
}

// New creates a Health. Pass time.Now (or a fake clock in tests).
func New(now func() time.Time) *Health {
	if now == nil {
		now = time.Now
	}
	return &Health{now: now, started: now()}
}

// TelegramCheck records the result of a getMe call (nil = it worked).
// The error text is stored for the status page: callers must make sure it
// contains no secrets (the logger masks the token, this text does not go through it).
func (h *Health) TelegramCheck(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tgEverTested = true
	h.tgCheckAt = h.now()
	if err != nil {
		h.tgCheckErr = "getMe fehlgeschlagen"
	} else {
		h.tgCheckErr = ""
	}
}

// TelegramPollError records an error reported by the polling loop.
func (h *Health) TelegramPollError() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tgPollErrAt = h.now()
}

// Tick records one heartbeat of the scheduler.
func (h *Health) Tick() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastTick = h.now()
}

// Uptime is the time since the program started.
func (h *Health) Uptime() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now().Sub(h.started)
}

// Check is one line on the status page.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Checks evaluates all health checks. dbPing is passed in so this package
// doesn't need to know about the database.
func (h *Health) Checks(ctx context.Context, dbPing func(context.Context) error) []Check {
	h.mu.Lock()
	now := h.now()

	tg := Check{Name: "Telegram"}
	switch {
	case !h.tgEverTested:
		tg.Detail = "noch nicht geprüft"
	case h.tgCheckErr != "":
		tg.Detail = h.tgCheckErr
	case now.Sub(h.tgCheckAt) > telegramCheckMaxAge:
		tg.Detail = fmt.Sprintf("letzte erfolgreiche Prüfung vor %s", round(now.Sub(h.tgCheckAt)))
	case !h.tgPollErrAt.IsZero() && now.Sub(h.tgPollErrAt) < telegramPollErrorWindow:
		tg.Detail = fmt.Sprintf("Fehler beim Abrufen vor %s", round(now.Sub(h.tgPollErrAt)))
	default:
		tg.OK = true
		tg.Detail = fmt.Sprintf("verbunden (geprüft vor %s)", round(now.Sub(h.tgCheckAt)))
	}

	sch := Check{Name: "Scheduler"}
	switch {
	case h.lastTick.IsZero():
		sch.Detail = "noch kein Herzschlag"
	case now.Sub(h.lastTick) > schedulerMaxAge:
		sch.Detail = fmt.Sprintf("letzter Herzschlag vor %s", round(now.Sub(h.lastTick)))
	default:
		sch.OK = true
		sch.Detail = fmt.Sprintf("läuft (Herzschlag vor %s)", round(now.Sub(h.lastTick)))
	}
	h.mu.Unlock() // the database call below may be slow, so don't hold the lock during it

	db := Check{Name: "Datenbank"}
	if err := dbPing(ctx); err != nil {
		db.Detail = "antwortet nicht"
	} else {
		db.OK = true
		db.Detail = "antwortet"
	}

	return []Check{tg, sch, db}
}

// Healthy is true if every check is OK.
func Healthy(checks []Check) bool {
	for _, c := range checks {
		if !c.OK {
			return false
		}
	}
	return true
}

// round makes durations readable: "12s", "3m0s" becomes "3 min".
func round(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}
