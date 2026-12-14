package bot

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/provider/aha"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// ahaFixtureServer plays aha's website with the recorded pages (internal/provider/aha/testdata),
// for the one address Opernplatz 1 in Hannover.
func ahaFixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	dir := filepath.Join("..", "provider", "aha", "testdata")
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			name := strings.ToLower(r.URL.Query().Get("gemeinde")) + "_" + r.URL.Query().Get("von") + "_letter.html"
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				http.NotFound(w, r)
				return
			}
			w.Write(read(name))
			return
		}
		_ = r.ParseForm()
		switch {
		case r.PostForm.Get("ical") != "":
			w.Header().Set("Content-Type", "text/calendar;charset=UTF-8")
			w.Write(read("hannover_opernplatz_1_ical.ics"))
		case r.PostForm.Get("ladeort") != "":
			w.Write(read("hannover_opernplatz_1_table.html"))
		default:
			w.Write(read("hannover_opernplatz_1_search.html"))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The whole chain with the real parts: real coverage registry, real street index and the real
// aha adapter reading the recorded website pages. Only Telegram and the website are fake.
func TestEndToEndHannoverWithRealPartsAndRecordedPages(t *testing.T) {
	cov, err := coverage.Load()
	if err != nil {
		t.Fatal(err)
	}
	idx, err := streets.Load()
	if err != nil {
		t.Fatal(err)
	}
	site := ahaFixtureServer(t)
	loc, _ := time.LoadLocation("Europe/Berlin")
	r := newRigOpts(t, func(o *Options) {
		o.Coverage, o.Streets = cov, idx
		o.Providers = map[string]provider.Provider{"aha": aha.New(aha.Options{BaseURL: site.URL, MinInterval: -1})}
		// The recorded calendar starts on 2026-12-14.
		o.Clock = func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, loc) }
	})

	r.say(t, 1, priv, "de", "/start")
	r.press(t, 1, priv, "wiz:start")
	r.say(t, 1, priv, "de", "30159")
	r.expectEdit(t, "bins", "Welche Tonnen hast du?")
	r.press(t, 1, priv, "wiz:binsdone")
	// OpenStreetMap doesn't list Opernplatz under 30159, so the street index finds nothing and the
	// user takes the "search anyway" way into aha's own street list (PLAN.md §3.9 step 6).
	r.say(t, 1, priv, "de", "Opernplatz 1")
	r.expectEdit(t, "not in the index", "nicht gefunden", "wiz:search")
	r.press(t, 1, priv, "wiz:search")
	r.expectEdit(t, "aha's list", "Liste des Entsorgers", "Opernplatz")
	r.press(t, 1, priv, "wiz:psug:0")
	r.expectEdit(t, "confirm", "Opernplatz 1, 30159 Hannover", "Die nächsten Abholungen", "Stimmt das?")
	r.press(t, 1, priv, "wiz:ok")
	r.expectEdit(t, "reminder step", "Wann soll ich dich erinnern")
	r.press(t, 1, priv, "wiz:remdone")
	r.expectEdit(t, "done", "Fertig")

	r.say(t, 1, priv, "de", "/next")
	got := r.lastSent(t).form["text"]
	if !strings.Contains(got, "Restmüll") && !strings.Contains(got, "Papier") && !strings.Contains(got, "Biotonne") {
		t.Errorf("/next shows no bins:\n%s", got)
	}
}
