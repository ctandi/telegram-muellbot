package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

// newTestServer builds a status page on top of a real temporary database.
func newTestServer(t *testing.T) (*Server, *health.Health, *health.Ring, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	h := health.New(time.Now)
	ring := health.NewRing(50)
	srv, err := New(Deps{Health: h, Store: st, Ring: ring, Version: "test-1.2.3", Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	return srv, h, ring, st
}

func get(t *testing.T, srv *Server, path string) (*http.Response, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

func TestHealthzIs503UntilEverythingWorks(t *testing.T) {
	srv, h, _, _ := newTestServer(t)

	res, body := get(t, srv, "/healthz")
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("fresh start: status = %d, want 503", res.StatusCode)
	}
	if !strings.Contains(body, "Telegram") || !strings.Contains(body, "Scheduler") {
		t.Errorf("body should name the failing checks, got %q", body)
	}
	if strings.Contains(body, "Datenbank") {
		t.Errorf("the database is fine and must not be listed: %q", body)
	}

	h.TelegramCheck(nil)
	h.Tick()
	res, body = get(t, srv, "/healthz")
	if res.StatusCode != http.StatusOK || strings.TrimSpace(body) != "ok" {
		t.Errorf("healthy: status = %d body = %q, want 200 ok", res.StatusCode, body)
	}
}

func TestIndexShowsStatusCountsAndProblems(t *testing.T) {
	srv, h, ring, st := newTestServer(t)
	h.TelegramCheck(nil)
	h.Tick()
	st.UpsertChat(context.Background(), 1, "private", "de", "Europe/Berlin")
	st.UpsertChat(context.Background(), 2, "private", "en", "Europe/Berlin")
	st.UpsertChat(context.Background(), -5, "group", "de", "Europe/Berlin")

	log := health.NewLogger(io.Discard, slog.LevelInfo, ring)
	log.Warn("something odd happened")

	res, body := get(t, srv, "/")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	for _, want := range []string{
		"Alles in Ordnung", "test-1.2.3", "something odd happened",
		"Telegram", "Scheduler", "Datenbank",
		`http-equiv="refresh"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page should contain %q", want)
		}
	}
	// The page has no login, so it may only show totals. Chat IDs must never appear.
	for _, secret := range []string{">-5<", "chat_id"} {
		if strings.Contains(body, secret) {
			t.Errorf("page leaks %q", secret)
		}
	}
}

func TestIndexWarnsWhenUnhealthy(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	_, body := get(t, srv, "/")
	if !strings.Contains(body, "Achtung: Problem") {
		t.Error("an unhealthy bot should be flagged on the page")
	}
}

// Log messages can contain text that came from outside (e.g. an error from a
// city website). The page must never turn it into HTML.
func TestLogMessagesAreEscaped(t *testing.T) {
	srv, _, ring, _ := newTestServer(t)
	health.NewLogger(io.Discard, slog.LevelInfo, ring).Error(`<script>alert("x")</script>`)
	_, body := get(t, srv, "/")
	if strings.Contains(body, "<script>alert") {
		t.Error("unescaped HTML from a log message reached the page")
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("expected the message in escaped form")
	}
}

func TestSecurityHeadersAndCSS(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	res, body := get(t, srv, "/static/style.css")
	if res.StatusCode != 200 || !strings.Contains(body, "--bg") || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/css") {
		t.Errorf("css not served correctly: %d %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") ||
		res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("security headers are missing")
	}
}

func TestUnknownPathIs404(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	if res, _ := get(t, srv, "/admin"); res.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", res.StatusCode)
	}
	// Only GET is allowed: nothing on this page changes anything.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}
}

func TestFormatUptime(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Minute:                                "5 Min",
		3*time.Hour + 12*time.Minute:                   "3 Std 12 Min",
		49*time.Hour + 5*time.Minute:                   "2 Tage 1 Std 5 Min",
		30 * time.Second:                               "1 Min", // rounds to the nearest minute
		2*time.Minute + 20*time.Second:                 "2 Min",
		26*time.Hour + 59*time.Minute + 40*time.Second: "1 Tag 3 Std 0 Min",
	} {
		if got := formatUptime(d); got != want {
			t.Errorf("formatUptime(%v) = %q, want %q", d, got, want)
		}
	}
}

// Requested cities are listed with counts only. Nobody who asked can be recognised.
func TestIndexListsCityRequestsWithoutWhoAsked(t *testing.T) {
	srv, h, _, st := newTestServer(t)
	h.TelegramCheck(nil)
	h.Tick()
	ctx := context.Background()
	for _, id := range []int64{111222333, 444555666} {
		st.UpsertChat(ctx, id, "private", "de", "Europe/Berlin")
		if _, _, err := st.AddCityRequest(ctx, id, "musterstadt", "Musterstadt <b>", "12345"); err != nil {
			t.Fatal(err)
		}
	}
	_, body := get(t, srv, "/")
	for _, want := range []string{"Städtewünsche", "Musterstadt &lt;b&gt;", "12345", "<td>2</td>", "offen"} {
		if !strings.Contains(body, want) {
			t.Errorf("page should contain %q", want)
		}
	}
	for _, secret := range []string{"111222333", "444555666"} {
		if strings.Contains(body, secret) {
			t.Errorf("page leaks a chat id %q", secret)
		}
	}
	if !strings.Contains(body, "OpenStreetMap") {
		t.Error("the page footer must credit OpenStreetMap (ODbL)")
	}
}

func TestTodayCountersAreShownAsTotalsOnly(t *testing.T) {
	srv, _, _, st := newTestServer(t)
	today := time.Now().In(time.UTC).Format("2006-01-02")
	if err := st.AddStat(context.Background(), today, "reminders_sent", 7); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Erinnerungen gesendet") || !strings.Contains(body, "<td>7</td>") {
		t.Errorf("today's counters are missing:\n%s", body)
	}
}
