package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// requestRow is one wished city on /requests. Only the city, a postal code and counts:
// nobody who asked can be recognised (PLAN.md §8.1).
type requestRow struct {
	Norm   string
	City   string
	ZIP    string
	Count  int
	First  string
	Last   string
	Status string
	Label  string
}

type requestsView struct {
	Open     []requestRow
	Closed   []requestRow // done and declined: folded away
	Version  string
	Now      string
	Err      bool
	Statuses []statusOption
}

type statusOption struct{ Value, Label string }

var statusOptions = []statusOption{
	{"open", "offen"}, {"planned", "geplant"}, {"done", "erledigt"}, {"declined", "abgelehnt"},
}

func (s *Server) handleRequests(w http.ResponseWriter, r *http.Request) {
	view := requestsView{Version: s.d.Version, Now: time.Now().In(s.d.Location).Format("02.01.2006 15:04:05"), Statuses: statusOptions}
	reqs, err := s.d.Store.CityRequestSummaries(r.Context())
	if err != nil {
		view.Err = true
	}
	for _, c := range reqs {
		row := requestRow{
			Norm: c.CityNorm, City: c.City, ZIP: c.ZIP, Count: c.Count, Status: c.Status, Label: statusLabel(c.Status),
			Last: time.Unix(c.Last, 0).In(s.d.Location).Format("02.01.2006"),
		}
		if c.Status == "done" || c.Status == "declined" {
			view.Closed = append(view.Closed, row)
		} else {
			view.Open = append(view.Open, row)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.reqs.ExecuteTemplate(w, "requests.html", view); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

// handleRequestStatus changes the status of a requested city. It is the only write action on the
// page, so it is protected against other websites sending the browser here: the request must
// come from this very page (Origin header = Host). A request without an Origin header is refused.
func (s *Server) handleRequestStatus(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	city, status := r.PostForm.Get("city"), r.PostForm.Get("status")
	valid := false
	for _, o := range statusOptions {
		valid = valid || o.Value == status
	}
	if city == "" || len(city) > 200 || !valid {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.d.Store.SetCityRequestStatus(r.Context(), city, status, time.Now()); err != nil {
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	s.invalidate()
	http.Redirect(w, r, "/requests", http.StatusSeeOther)
}

// sameOrigin is true if the Origin header names this server.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && u.Host == r.Host
}

// handleJSON serves the dashboard data for monitoring tools (Uptime Kuma, Home Assistant).
func (s *Server) handleJSON(w http.ResponseWriter, r *http.Request) {
	snap, err := s.snapshot(r.Context())
	if err != nil {
		http.Error(w, "database error", http.StatusInternalServerError)
		return
	}
	checks := s.checks(r.Context())
	snap.Healthy = healthy(checks)
	snap.Checks = nil
	for _, c := range checks {
		l := Line{Name: c.Name, Light: "bad", Detail: c.Detail}
		if c.OK {
			l.Light = "ok"
		}
		snap.Checks = append(snap.Checks, l)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(snap)
}
