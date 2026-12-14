package web

import (
	"context"
	"fmt"
	"html/template"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/bot/screens"
	"github.com/ctandi/telegram-muellbot/internal/store"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// The snapshot is everything the dashboard shows, built from the database and a few live
// values. It contains TOTALS only: counts per town, per service, per day. The page has no
// login, so nothing in here may identify a person (PLAN.md §8.1); a test checks that.

// Light is a traffic light: "ok", "warn" or "bad".
type Light string

func (l Light) Emoji() string {
	switch l {
	case "ok":
		return "🟢"
	case "warn":
		return "🟡"
	}
	return "🔴"
}

// Bar is one row of a "how many per X" table; Pct is the width of its bar (0-100).
type Bar struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	Pct   int    `json:"-"`
}

// Line is a checked fact with a traffic light.
type Line struct {
	Name   string `json:"name"`
	Light  Light  `json:"light"`
	Detail string `json:"detail"`
}

// Stat is a counter for today and for the last 7 days.
type Stat struct {
	Label string `json:"label"`
	Today int    `json:"today"`
	Week  int    `json:"week"`
}

// ProviderView is one data source on the dashboard.
type ProviderView struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Light       Light         `json:"light"`
	Addresses   int           `json:"addresses"`
	LastOK      string        `json:"last_ok"`
	Fails       int           `json:"fails_in_a_row"`
	LastError   string        `json:"last_error,omitempty"`
	DataUntil   string        `json:"data_until"`
	Waiting     int           `json:"waiting"`
	FetchesDay  int           `json:"fetches_today"`
	Budget      int           `json:"daily_budget"`
	Paused      string        `json:"paused,omitempty"`
	Published   string        `json:"published_until,omitempty"`
	LastProbe   string        `json:"last_probe,omitempty"`
	NextBulk    string        `json:"next_bulk_fetch,omitempty"`
	PlannedSVG  template.HTML `json:"-"`
	PlannedList []int         `json:"planned_next_14_days"`
}

// Snapshot is the dashboard data. The JSON form is /api/status.json.
type Snapshot struct {
	GeneratedAt string `json:"generated_at"`
	Version     string `json:"version"`
	Uptime      string `json:"uptime"`
	Healthy     bool   `json:"healthy"`
	Checks      []Line `json:"checks"`
	Users       struct {
		Active, Private, Groups, Paused, Deactivated, Total, New7, New30 int
	} `json:"users"`
	Cities        []Bar          `json:"by_city"`
	Services      []Bar          `json:"by_service"`
	UnsureChats   int            `json:"unsure_service_choices"`
	Coverage      []Line         `json:"coverage"`
	UnknownLabels []string       `json:"unknown_waste_labels"`
	Activity      []Stat         `json:"activity"`
	DoneRate      string         `json:"done_rate"`
	Street        []Stat         `json:"street_input"`
	Rotation      string         `json:"rotation"`
	System        []Line         `json:"system"`
	Providers     []ProviderView `json:"providers"`
	Attribution   string         `json:"attribution"`

	NewChatsSVG    template.HTML `json:"-"`
	RemindersSVG   template.HTML `json:"-"`
	WindowSVG      template.HTML `json:"-"`
	NewChatsTotal  int           `json:"-"`
	RemindersTotal int           `json:"-"`
}

// activityKeys are the counters of "Aktivität" (stats_daily key, label).
var activityKeys = []struct{ Key, Label string }{
	{"reminders_sent", "Erinnerungen gesendet"},
	{"followups", "Nachfass-Erinnerungen"},
	{"snoozes", "„In 1 Std. nochmal“"},
	{"done_pressed", "„Rausgestellt“ gedrückt"},
	{"schedule_changed", "Abholtermine geändert (vom Entsorger)"},
}

// streetKeys count how street input was resolved (counts only, never what was typed).
var streetKeys = []struct{ Key, Label string }{
	{"street_exact", "Straße sofort erkannt"},
	{"street_suggest", "Vorschläge angezeigt („Meintest du“)"},
	{"street_none", "Straße nicht gefunden"},
	{"street_provider", "Liste des Entsorgers genutzt"},
}

const defaultBudget = 300

func (s *Server) snapshot(ctx context.Context) (Snapshot, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if !s.snapAt.IsZero() && time.Since(s.snapAt) < countsCacheTTL {
		return s.snap, s.snapErr
	}
	s.snap, s.snapErr = s.buildSnapshot(ctx)
	s.snapAt = time.Now()
	return s.snap, s.snapErr
}

// invalidate makes the next page view rebuild the numbers (after a status change).
func (s *Server) invalidate() {
	s.cacheMu.Lock()
	s.snapAt = time.Time{}
	s.cacheMu.Unlock()
}

func (s *Server) buildSnapshot(ctx context.Context) (Snapshot, error) {
	now := time.Now()
	loc := s.d.Location
	var sn Snapshot
	sn.GeneratedAt = now.In(loc).Format("02.01.2006 15:04:05")
	sn.Version = s.d.Version
	sn.Uptime = formatUptime(s.d.Health.Uptime())
	sn.Attribution = "Straßendaten © OpenStreetMap-Mitwirkende (ODbL), via OpenPLZ"

	d, err := s.d.Store.Dashboard(ctx, now, loc, waste.Other.Bit())
	if err != nil {
		return sn, err
	}
	sn.Users.Active, sn.Users.Private, sn.Users.Groups = d.Users.Active, d.Users.Private, d.Users.Groups
	sn.Users.Paused, sn.Users.Deactivated, sn.Users.Total = d.Users.Paused, d.Users.Deactivated, d.Users.Total
	sn.Users.New7, sn.Users.New30 = d.Users.New7, d.Users.New30

	// By city: area names come from the coverage registry.
	names := map[string]string{}
	for _, a := range s.d.Areas {
		names[a.ID] = a.Name
	}
	for _, c := range d.ByArea {
		name := names[c.Name]
		if name == "" {
			name = c.Name
		}
		sn.Cities = append(sn.Cities, Bar{Name: name, Count: c.Count})
	}
	sn.Cities = scale(sn.Cities)

	// By service: chats per data source, plus operators that are not the data source (Remondis).
	for _, c := range d.BySource {
		sn.Services = append(sn.Services, Bar{Name: screens.OperatorName(c.Name), Count: c.Count})
	}
	remondis := map[string][]string{} // operator -> area IDs
	for _, a := range s.d.Areas {
		for _, b := range a.Bins {
			for _, o := range b.Options {
				if b.Type == waste.Packaging && o.Operator != screens.OperatorName(o.Source) {
					remondis[o.Operator] = append(remondis[o.Operator], a.ID)
				}
			}
		}
	}
	ops := make([]string, 0, len(remondis))
	for op := range remondis {
		ops = append(ops, op)
	}
	sort.Strings(ops)
	for _, op := range ops {
		n, err := s.d.Store.CountChatsWithBinInAreas(ctx, remondis[op], waste.Packaging.Bit())
		if err != nil {
			return sn, err
		}
		sn.Services = append(sn.Services, Bar{Name: op + " (gelbe Tonne, Termine über aha)", Count: n})
	}
	sort.SliceStable(sn.Services, func(i, j int) bool {
		if sn.Services[i].Count != sn.Services[j].Count {
			return sn.Services[i].Count > sn.Services[j].Count
		}
		return sn.Services[i].Name < sn.Services[j].Name
	})
	sn.Services = scale(sn.Services)
	sn.UnsureChats = d.UnsureChats

	// Data coverage (PLAN.md §8.1, §3.8).
	cov := Line{Name: "Adressen ohne Termin in den nächsten 14 Tagen", Light: "ok", Detail: strconv.Itoa(d.NoDates14)}
	if d.NoDates14 > 0 {
		cov.Light = "warn"
	}
	sn.Coverage = append(sn.Coverage, cov)
	for _, op := range ops {
		missing, err := s.d.Store.CountMissingBinDates(ctx, remondis[op], waste.Packaging.Bit(), now.In(loc).Format("2006-01-02"))
		if err != nil {
			return sn, err
		}
		l := Line{Name: op + ": Termine der gelben Tonne kommen von aha", Light: "ok", Detail: "alle Adressen haben Termine"}
		if missing > 0 {
			l.Light, l.Detail = "bad", fmt.Sprintf("%d Adressen ohne Termine der gelben Tonne – Abdeckung prüfen (PLAN.md §3.8)", missing)
		}
		sn.Coverage = append(sn.Coverage, l)
	}
	sn.UnknownLabels = d.UnknownLabel

	// Activity counters: today and the last 7 days.
	series := map[string][]store.DayCount{}
	for _, k := range activityKeys {
		ser, err := s.d.Store.StatSeries(ctx, now, loc, 30, k.Key)
		if err != nil {
			return sn, err
		}
		series[k.Key] = ser
		sn.Activity = append(sn.Activity, Stat{Label: k.Label, Today: ser[len(ser)-1].Count, Week: store.SumDays(ser, 7)})
	}
	for _, k := range streetKeys {
		ser, err := s.d.Store.StatSeries(ctx, now, loc, 7, k.Key)
		if err != nil {
			return sn, err
		}
		sn.Street = append(sn.Street, Stat{Label: k.Label, Today: ser[len(ser)-1].Count, Week: store.SumDays(ser, 7)})
	}
	if d.DoneRate.Days > 0 {
		sn.DoneRate = fmt.Sprintf("%d %% (%d von %d Abholtagen der letzten 7 Tage)", d.DoneRate.Done*100/d.DoneRate.Days, d.DoneRate.Done, d.DoneRate.Days)
	} else {
		sn.DoneRate = "noch keine Daten"
	}
	if d.Rotation.Groups > 0 {
		sn.Rotation = fmt.Sprintf("%d Gruppen, im Schnitt %.1f Mitglieder", d.Rotation.Groups, float64(d.Rotation.Members)/float64(d.Rotation.Groups))
	} else {
		sn.Rotation = "noch keine Gruppe nutzt die Reihenfolge"
	}

	// Charts.
	nc := make([]bar, 0, len(d.NewPerDay))
	for i, dc := range d.NewPerDay {
		nc = append(nc, bar{Label: shortDay(dc.Day), Value: dc.Count, Tick: tickEvery(i, len(d.NewPerDay), 7, shortDay(dc.Day))})
		sn.NewChatsTotal += dc.Count
	}
	sn.NewChatsSVG = barsSVG(nc, " neue Chats")
	rs := series["reminders_sent"]
	rb := make([]bar, 0, len(rs))
	for i, dc := range rs {
		rb = append(rb, bar{Label: shortDay(dc.Day), Value: dc.Count, Tick: tickEvery(i, len(rs), 7, shortDay(dc.Day))})
		sn.RemindersTotal += dc.Count
	}
	sn.RemindersSVG = barsSVG(rb, " Erinnerungen")
	wb := make([]bar, 24)
	for h := range wb {
		wb[h] = bar{Label: fmt.Sprintf("%d–%d Uhr", h, h+1), Value: d.WindowLoad[h]}
		if h%3 == 0 {
			wb[h].Tick = strconv.Itoa(h)
		}
	}
	sn.WindowSVG = barsSVG(wb, " Erinnerungen")

	sn.System = s.systemLines(ctx, now, d, series)
	sn.Providers = s.providerViews(ctx, now, d)
	return sn, nil
}

func scale(rows []Bar) []Bar {
	max := 0
	for _, r := range rows {
		if r.Count > max {
			max = r.Count
		}
	}
	for i := range rows {
		if max > 0 {
			rows[i].Pct = rows[i].Count * 100 / max
		}
	}
	return rows
}

func shortDay(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.Format("02.01.")
}

// tickEvery labels every step-th bar and the last one.
func tickEvery(i, n, step int, label string) string {
	if (n-1-i)%step == 0 {
		return label
	}
	return ""
}

func (s *Server) systemLines(ctx context.Context, now time.Time, d store.Dashboard, series map[string][]store.DayCount) []Line {
	var out []Line
	sent := lastCount(series["reminders_sent"])
	late, _ := s.d.Store.Stat(ctx, now.In(s.d.Location).Format("2006-01-02"), "reminders_late")
	l := Line{Name: "Erinnerungen außerhalb ihres Zeitfensters (heute)", Light: "ok", Detail: fmt.Sprintf("%d von %d", late, sent)}
	if late > 0 {
		l.Light = "warn"
	}
	if sent > 0 && late*100 > sent {
		l.Light = "bad"
	}
	out = append(out, l)

	if s.d.Queue != nil {
		n, oldest := s.d.Queue()
		q := Line{Name: "Warteschlange zum Senden", Light: "ok", Detail: fmt.Sprintf("%d wartend", n)}
		if n > 0 {
			q.Detail += ", ältestes seit " + shortDuration(oldest)
		}
		if oldest > 10*time.Minute {
			q.Light = "warn"
		}
		out = append(out, q)
	}
	day := now.In(s.d.Location).Format("2006-01-02")
	r429, _ := s.d.Store.Stat(ctx, day, "tg_429")
	r403, _ := s.d.Store.Stat(ctx, day, "tg_403")
	tl := Line{Name: "Telegram-Fehler (heute)", Light: "ok", Detail: fmt.Sprintf("%d × „zu schnell“ (429), %d × Chat nicht erreichbar (403)", r429, r403)}
	if r429 > 0 {
		tl.Light = "warn"
	}
	out = append(out, tl)

	db := Line{Name: "Datenbank", Light: "ok", Detail: fmt.Sprintf("%d Chats, %d Adressen, %d Abholtermine, %d Erinnerungen", d.Tables.Chats, d.Tables.Addresses, d.Tables.Pickups, d.Tables.Reminders)}
	if s.d.DBPath != "" {
		if fi, err := os.Stat(s.d.DBPath); err == nil {
			db.Detail += ", Datei " + size(fi.Size())
		}
		if fi, err := os.Stat(s.d.DBPath + "-wal"); err == nil {
			db.Detail += ", WAL " + size(fi.Size())
		}
	}
	out = append(out, db)

	bk := Line{Name: "Letztes Backup", Light: "warn", Detail: "noch keins"}
	if v, ok, err := s.d.Store.MetaGet(ctx, "last_backup_at"); err == nil && ok {
		if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
			age := now.Sub(time.Unix(sec, 0))
			bk.Detail = time.Unix(sec, 0).In(s.d.Location).Format("02.01.2006 15:04")
			bk.Light = "ok"
			if age > 36*time.Hour {
				bk.Light = "bad"
				bk.Detail += " (älter als 36 Stunden)"
			}
		}
	}
	out = append(out, bk)
	return out
}

func lastCount(s []store.DayCount) int {
	if len(s) == 0 {
		return 0
	}
	return s[len(s)-1].Count
}

func (s *Server) providerViews(ctx context.Context, now time.Time, d store.Dashboard) []ProviderView {
	byID := map[string]store.ProviderRow{}
	for _, p := range d.Providers {
		byID[p.Provider] = p
	}
	ids := append([]string(nil), s.d.ProviderIDs...)
	for id := range byID {
		found := false
		for _, x := range ids {
			found = found || x == id
		}
		if !found {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	today := now.In(s.d.Location).Format("2006-01-02")
	var out []ProviderView
	for _, id := range ids {
		p := byID[id]
		v := ProviderView{ID: id, Name: screens.OperatorName(id), Addresses: p.Addresses, Fails: p.MaxFails, LastError: p.LastError, Waiting: p.Waiting, Budget: defaultBudget}
		v.FetchesDay, _ = s.d.Store.Stat(ctx, today, "fetches_"+id)
		if p.LastOKAt > 0 {
			v.LastOK = ago(now.Sub(time.Unix(p.LastOKAt, 0)))
		} else {
			v.LastOK = "noch nie"
		}
		switch {
		case p.DataUntilMax == "":
			v.DataUntil = "–"
		case p.DataUntilMin == p.DataUntilMax:
			v.DataUntil = "bis " + dayLong(p.DataUntilMax)
		default:
			v.DataUntil = "bis " + dayLong(p.DataUntilMin) + " … " + dayLong(p.DataUntilMax)
		}
		// Traffic light: failed attempt = yellow, three failures in a row or a pause = red. The age of
		// the last success says little, because fetches can be days apart by design (PLAN.md §3.5).
		v.Light = "ok"
		if p.Failing > 0 {
			v.Light = "warn"
		}
		if p.MaxFails >= 3 || p.State.ConsecutiveFail >= 3 {
			v.Light = "bad"
		}
		if p.State.PausedUntil > now.Unix() {
			v.Light = "bad"
			v.Paused = "pausiert bis " + time.Unix(p.State.PausedUntil, 0).In(s.d.Location).Format("02.01. 15:04")
		}
		if p.State.PublishedUntil != "" {
			v.Published = "Entsorger hat Termine bis " + dayLong(p.State.PublishedUntil) + " veröffentlicht"
		}
		if p.State.LastProbeAt > 0 {
			v.LastProbe = "Test-Adresse zuletzt vor " + shortDuration(now.Sub(time.Unix(p.State.LastProbeAt, 0)))
		}
		if p.State.NextRefreshAt > 0 {
			v.NextBulk = time.Unix(p.State.NextRefreshAt, 0).In(s.d.Location).Format("02.01. 15:04")
		}
		pl := make([]bar, 0, len(p.Planned))
		for i, dc := range p.Planned {
			pl = append(pl, bar{Label: shortDay(dc.Day), Value: dc.Count, Tick: tickEvery(i, len(p.Planned), 7, shortDay(dc.Day))})
			v.PlannedList = append(v.PlannedList, dc.Count)
		}
		v.PlannedSVG = barsSVG(pl, " geplante Abrufe")
		out = append(out, v)
	}
	return out
}

func dayLong(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.Format("02.01.2006")
}

func ago(d time.Duration) string { return "vor " + shortDuration(d) }

func shortDuration(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return "weniger als 2 Min"
	case d < 90*time.Minute:
		return fmt.Sprintf("%d Min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d Std", int(d.Hours()))
	}
	return fmt.Sprintf("%d Tagen", int(d.Hours()/24))
}

func size(n int64) string {
	switch {
	case n < 1<<20:
		return fmt.Sprintf("%.0f KB", float64(n)/1024)
	case n < 1<<30:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}
