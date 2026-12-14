package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// A world with recognisable "personal" strings. None of them may ever reach a page.
const (
	secretChat    = "987654321"
	secretAddress = "Geheimstrasse 99"
	secretName    = "Hans Geheim"
	secretUser    = "hans_geheim_tg"
)

func dashboardServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := health.New(time.Now)
	h.TelegramCheck(nil)
	h.Tick()

	areas := []coverage.Area{
		{ID: "hannover", Name: "Hannover", Bins: []coverage.Bin{
			{Type: waste.Packaging, Options: []coverage.Option{{Operator: "aha", Source: "aha"}}}}},
		{ID: "garbsen", Name: "Garbsen", Bins: []coverage.Bin{
			{Type: waste.Packaging, Options: []coverage.Option{{Operator: "Remondis", Source: "aha"}}}}},
	}
	srv, err := New(Deps{
		Health: h, Store: st, Ring: health.NewRing(50), Version: "test-9", Location: time.UTC,
		Areas: areas, ProviderIDs: []string{"aha", "alba_bs", "srh", "cederbaum_bs"},
		Queue: func() (int, time.Duration) { return 3, 2 * time.Minute },
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	for _, id := range []int64{987654321, 2, -3} {
		typ := "private"
		if id < 0 {
			typ = "group"
		}
		if _, err := st.UpsertChat(ctx, id, typ, "de", "Europe/Berlin"); err != nil {
			t.Fatal(err)
		}
	}
	day := now.AddDate(0, 0, 2).Format("2006-01-02")
	for _, key := range []string{"aha:one", "aha:two"} {
		bit := waste.Residual.Bit()
		if key == "aha:two" {
			bit = waste.Residual.Bit() // garbsen schedule: no yellow bin dates → the coverage check must go red
		}
		if err := st.SavePickups(ctx, store.AddressRow{Key: key, Provider: "aha", ParamsJSON: "{}", City: "X"},
			[]store.PickupRow{{Day: day, TypeBit: bit, RawLabel: "Restmüll"}}, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SaveSetup(ctx, store.SetupResult{ChatID: 987654321, ZIP: "30159", AreaID: "hannover", AddressLabel: secretAddress,
		TypesMask: waste.Residual.Bit(), Sources: []store.SourceRow{{AddressKey: "aha:one", TypesMask: waste.Residual.Bit()}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSetup(ctx, store.SetupResult{ChatID: 2, ZIP: "30823", AreaID: "garbsen", AddressLabel: secretAddress,
		TypesMask: waste.Residual.Bit() | waste.Packaging.Bit(), Sources: []store.SourceRow{{AddressKey: "aha:two", TypesMask: waste.Residual.Bit() | waste.Packaging.Bit()}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReminder(ctx, store.Reminder{ChatID: 2, DayOffset: -1, WindowStartMin: 18 * 60}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec("INSERT INTO rotation_members (chat_id, user_id, display_name, position) VALUES (-3, 55, ?, 0)", secretName); err != nil {
		t.Fatal(err)
	}
	if _, err := st.W.Exec("INSERT INTO pickup_notices (chat_id, pickup_day, done_by_user, done_by_name) VALUES (2, ?, 55, ?)", day, secretUser); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AddCityRequest(ctx, 2, "musterstadt", "Musterstadt", "12345"); err != nil {
		t.Fatal(err)
	}
	today := now.In(time.UTC).Format("2006-01-02")
	for k, n := range map[string]int{"reminders_sent": 40, "reminders_late": 1, "followups": 5, "street_exact": 9, "street_suggest": 3, "street_none": 1, "tg_429": 2, "fetches_aha": 12} {
		if err := st.AddStat(ctx, today, k, n); err != nil {
			t.Fatal(err)
		}
	}
	return srv, st
}

func TestDashboardShowsEverySection(t *testing.T) {
	srv, _ := dashboardServer(t)
	_, body := get(t, srv, "/")
	for _, want := range []string{
		"Nutzer", "Nach Stadt", "Hannover", "Garbsen", "Nach Entsorger", "Remondis (gelbe Tonne, Termine über aha)",
		"Datenabdeckung", "Aktivität", "Erinnerungen pro Tag", "Straßeneingabe", "Straße sofort erkannt",
		"System", "Warteschlange zum Senden", "3 wartend", "Beliebte Zeitfenster", "Datenquellen",
		"Stadtreinigung Hamburg", "ALBA", "Cederbaum", "Abrufe heute: 12 von 300", "Geplante Abrufe",
		"Städtewünsche", "Musterstadt", "Letzte Probleme", "OpenStreetMap",
		"<svg", "Reihenfolge in Gruppen: 1 Gruppen",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
	// The Garbsen schedule has no yellow-bin dates: the coverage check must be red.
	if !strings.Contains(body, "Abdeckung prüfen") {
		t.Error("the Remondis coverage check should be red when a schedule has no yellow-bin dates")
	}
	// Telegram said "too fast" today: the line is yellow.
	if !strings.Contains(body, "2 × „zu schnell“") {
		t.Error("Telegram errors are missing")
	}
}

// The page has no login: nothing that identifies a person may appear, on any page or in the JSON.
func TestNoPersonalDataOnAnyPage(t *testing.T) {
	srv, _ := dashboardServer(t)
	for _, path := range []string{"/", "/requests", "/api/status.json", "/healthz"} {
		_, body := get(t, srv, path)
		for _, secret := range []string{secretChat, secretAddress, secretName, secretUser, "Geheim", "30159", "30823"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaks %q", path, secret)
			}
		}
	}
}

func TestStatusJSONHasTheSameNumbers(t *testing.T) {
	srv, _ := dashboardServer(t)
	res, body := get(t, srv, "/api/status.json")
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("status %d type %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var v struct {
		Healthy bool `json:"healthy"`
		Users   struct{ Active, Private, Groups int }
		ByCity  []struct {
			Name  string
			Count int
		} `json:"by_city"`
		Providers []struct {
			ID           string
			FetchesToday int `json:"fetches_today"`
		}
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, body)
	}
	if !v.Healthy || v.Users.Active != 3 || v.Users.Private != 2 || v.Users.Groups != 1 || len(v.ByCity) != 2 {
		t.Errorf("json = %+v", v)
	}
	found := false
	for _, p := range v.Providers {
		if p.ID == "aha" && p.FetchesToday == 12 {
			found = true
		}
	}
	if !found {
		t.Errorf("providers = %+v", v.Providers)
	}
}

func TestRequestsPageChangesAStatus(t *testing.T) {
	srv, st := dashboardServer(t)
	_, body := get(t, srv, "/requests")
	if !strings.Contains(body, "Musterstadt") || !strings.Contains(body, "12345") || !strings.Contains(body, `name="city" value="musterstadt"`) {
		t.Fatalf("requests page:\n%s", body)
	}

	post := func(origin string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://nas:8095/requests/status", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	form := url.Values{"city": {"musterstadt"}, "status": {"planned"}}

	// A page on another site can make the browser send this form, but it cannot fake the Origin header.
	if rec := post("http://evil.example", form); rec.Code != http.StatusForbidden {
		t.Errorf("foreign origin: status %d, want 403", rec.Code)
	}
	if rec := post("", form); rec.Code != http.StatusForbidden {
		t.Errorf("no origin: status %d, want 403", rec.Code)
	}
	if rec := post("http://nas:8095", url.Values{"city": {"musterstadt"}, "status": {"bogus"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus status: %d, want 400", rec.Code)
	}
	if rec := post("http://nas:8095", url.Values{"status": {"done"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("no city: %d, want 400", rec.Code)
	}
	reqs, _ := st.CityRequestSummaries(context.Background())
	if reqs[0].Status != "open" {
		t.Fatalf("a refused request changed the status to %q", reqs[0].Status)
	}

	rec := post("http://nas:8095", form)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/requests" {
		t.Fatalf("valid post: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	reqs, _ = st.CityRequestSummaries(context.Background())
	if reqs[0].Status != "planned" {
		t.Errorf("status = %q, want planned", reqs[0].Status)
	}
	// "done" moves the row into the folded part.
	post("http://nas:8095", url.Values{"city": {"musterstadt"}, "status": {"done"}})
	_, body = get(t, srv, "/requests")
	if !strings.Contains(body, "Erledigt und abgelehnt (1)") {
		t.Errorf("a done request should be folded away:\n%s", body)
	}
}

func TestChartIsEscapedAndScaled(t *testing.T) {
	svg := string(barsSVG([]bar{{Label: `<b>"x"</b>`, Value: 10, Tick: "a"}, {Label: "y", Value: 5}}, " u"))
	if strings.Contains(svg, "<b>") || !strings.Contains(svg, "&lt;b&gt;") {
		t.Errorf("label not escaped: %s", svg)
	}
	if strings.Count(svg, `class="bar"`) != 2 || !strings.Contains(svg, ": 10 u") {
		t.Errorf("bars missing: %s", svg)
	}
	if empty := string(barsSVG(nil, "")); !strings.Contains(empty, "<svg") {
		t.Error("an empty chart must still be valid")
	}
	if zero := string(barsSVG([]bar{{Label: "a", Value: 0}}, "")); strings.Contains(zero, "NaN") {
		t.Errorf("all-zero chart broke: %s", zero)
	}
}

// Without the optional dependencies (as in the tests of the basic page) the page still works.
func TestDashboardWithoutOptionalDeps(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	res, body := get(t, srv, "/")
	if res.StatusCode != 200 || !strings.Contains(body, "Datenquellen") {
		t.Errorf("status %d", res.StatusCode)
	}
}
