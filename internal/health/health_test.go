package health

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// fakeClock lets a test move time forward without waiting.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestHealth() (*Health, *fakeClock) {
	c := &fakeClock{t: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)}
	return New(c.now), c
}

func dbOK(context.Context) error   { return nil }
func dbDown(context.Context) error { return errors.New("down") }

func byName(checks []Check, name string) Check {
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	return Check{}
}

func TestEverythingRedAtStart(t *testing.T) {
	h, _ := newTestHealth()
	checks := h.Checks(context.Background(), dbOK)
	if Healthy(checks) {
		t.Error("a fresh start must not report healthy before Telegram was checked")
	}
	if !byName(checks, "Datenbank").OK {
		t.Error("database check should be green")
	}
}

func TestHealthyWhenAllSignalsArePresent(t *testing.T) {
	h, _ := newTestHealth()
	h.TelegramCheck(nil)
	h.Tick()
	if checks := h.Checks(context.Background(), dbOK); !Healthy(checks) {
		t.Errorf("expected healthy, got %+v", checks)
	}
}

func TestTelegramGoesRedWhenTheCheckIsStale(t *testing.T) {
	h, c := newTestHealth()
	h.TelegramCheck(nil)
	h.Tick()
	c.advance(4 * time.Minute)
	h.Tick()
	if byName(h.Checks(context.Background(), dbOK), "Telegram").OK {
		t.Error("Telegram should be red after 4 minutes without a successful check")
	}
}

func TestTelegramGoesRedAfterPollError_ThenRecovers(t *testing.T) {
	h, c := newTestHealth()
	h.TelegramCheck(nil)
	h.TelegramPollError()
	if byName(h.Checks(context.Background(), dbOK), "Telegram").OK {
		t.Error("Telegram should be red right after a polling error")
	}
	c.advance(2*time.Minute + time.Second)
	h.TelegramCheck(nil)
	if !byName(h.Checks(context.Background(), dbOK), "Telegram").OK {
		t.Error("Telegram should recover once the error is older than 2 minutes")
	}
}

func TestFailedGetMeIsRedAndDoesNotLeakTheError(t *testing.T) {
	h, _ := newTestHealth()
	h.TelegramCheck(errors.New("Post https://api.telegram.org/bot123:SECRET/getMe: timeout"))
	c := byName(h.Checks(context.Background(), dbOK), "Telegram")
	if c.OK {
		t.Error("a failed getMe must be red")
	}
	if strings.Contains(c.Detail, "SECRET") {
		t.Errorf("status page text leaks the token: %q", c.Detail)
	}
}

func TestSchedulerStale(t *testing.T) {
	h, c := newTestHealth()
	h.Tick()
	c.advance(3 * time.Minute)
	if byName(h.Checks(context.Background(), dbOK), "Scheduler").OK {
		t.Error("scheduler should be red after 3 minutes without a heartbeat")
	}
}

func TestDatabaseDown(t *testing.T) {
	h, _ := newTestHealth()
	h.TelegramCheck(nil)
	h.Tick()
	checks := h.Checks(context.Background(), dbDown)
	if byName(checks, "Datenbank").OK || Healthy(checks) {
		t.Error("a database that doesn't answer must make the bot unhealthy")
	}
}

func TestUptime(t *testing.T) {
	h, c := newTestHealth()
	c.advance(90 * time.Minute)
	if h.Uptime() != 90*time.Minute {
		t.Errorf("uptime = %v", h.Uptime())
	}
}

// ---- logging ------------------------------------------------------------

func TestRingKeepsNewestFirstAndWraps(t *testing.T) {
	r := NewRing(3)
	if len(r.Entries()) != 0 {
		t.Error("new ring should be empty")
	}
	for _, m := range []string{"a", "b", "c", "d", "e"} {
		r.Add(Entry{Message: m})
	}
	got := r.Entries()
	if len(got) != 3 || got[0].Message != "e" || got[1].Message != "d" || got[2].Message != "c" {
		t.Errorf("entries = %+v, want e, d, c", got)
	}
}

func TestLoggerCopiesOnlyWarningsAndErrorsIntoTheRing(t *testing.T) {
	var out bytes.Buffer
	ring := NewRing(10)
	log := NewLogger(&out, slog.LevelDebug, ring)

	log.Debug("debug line")
	log.Info("info line")
	log.Warn("warn line", "provider", "aha")
	log.With("component", "bot").Error("error line", "n", 3)

	entries := ring.Entries()
	if len(entries) != 2 {
		t.Fatalf("ring has %d entries, want 2 (warn + error): %+v", len(entries), entries)
	}
	if entries[1].Message != "warn line provider=aha" {
		t.Errorf("warn entry = %q", entries[1].Message)
	}
	if entries[0].Message != "error line component=bot n=3" {
		t.Errorf("error entry = %q", entries[0].Message)
	}
	if strings.Count(out.String(), "\n") != 4 {
		t.Errorf("JSON output should have all 4 lines:\n%s", out.String())
	}
}

// The token appears in every Telegram URL, and Go's network errors print URLs.
func TestLoggerMasksSecretsEverywhere(t *testing.T) {
	const secret = "123456789:AAH-super-secret-token-value"
	var out bytes.Buffer
	ring := NewRing(10)
	log := NewLogger(&out, slog.LevelDebug, ring, secret)

	err := errors.New("Post \"https://api.telegram.org/bot" + secret + "/getUpdates\": context deadline exceeded")
	log.Warn("failed "+secret, "err", err, "text", "x"+secret, "group", slog.Group("g", "inner", secret))
	log.With("fixed", secret).Error("again")

	for _, e := range ring.Entries() {
		if strings.Contains(e.Message, secret) {
			t.Errorf("the status page would show the token: %q", e.Message)
		}
	}
	if strings.Contains(out.String(), secret) {
		t.Errorf("the log output contains the token:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "[geheim]") {
		t.Errorf("expected the masked marker in the output:\n%s", out.String())
	}
}

func TestLoggerRespectsLevel(t *testing.T) {
	var out bytes.Buffer
	log := NewLogger(&out, slog.LevelWarn, NewRing(5))
	log.Info("hidden")
	log.Warn("shown")
	if strings.Contains(out.String(), "hidden") || !strings.Contains(out.String(), "shown") {
		t.Errorf("level filter broken:\n%s", out.String())
	}
}
