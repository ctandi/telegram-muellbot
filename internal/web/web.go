// Package web serves the status page for the local network (PLAN.md §8.1).
//
// There is deliberately no login and no HTTPS: the page is only meant to be
// reachable inside the home network. Because anyone who can reach it can read
// it, it shows totals only, never addresses, names or chat IDs.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/health"
	"github.com/ctandi/telegram-muellbot/internal/store"
)

//go:embed templates/index.html static/style.css
var assets embed.FS

// Deps are the things the status page reads from.
type Deps struct {
	Health   *health.Health
	Store    *store.Store
	Ring     *health.Ring
	Version  string
	Location *time.Location // time zone for the times shown on the page
}

// Server is the status web server.
type Server struct {
	d     Deps
	index *template.Template
	css   []byte

	// The numbers are cached for a minute, so reloading the page (or a
	// monitoring tool polling it) never causes more than one query round per minute.
	cacheMu     sync.Mutex
	cachedAt    time.Time
	cachedChats store.ChatCounts
	cachedErr   error
}

const countsCacheTTL = time.Minute

// New prepares the templates. It fails at startup, not at the first page view, if they are broken.
func New(d Deps) (*Server, error) {
	tmpl, err := template.ParseFS(assets, "templates/index.html")
	if err != nil {
		return nil, fmt.Errorf("parse status page template: %w", err)
	}
	css, err := assets.ReadFile("static/style.css")
	if err != nil {
		return nil, err
	}
	if d.Location == nil {
		d.Location = time.UTC
	}
	return &Server{d: d, index: tmpl, css: css}, nil
}

// Handler returns the HTTP routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /static/style.css", s.handleCSS)
	return securityHeaders(mux)
}

// securityHeaders limits what a browser may do with the page. Cheap, and
// worth having even on a home network.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// Run serves until ctx is cancelled, then shuts down gracefully.
func (s *Server) Run(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()

	select {
	case err := <-errc:
		return err // the server could not start, e.g. the port is taken
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func (s *Server) checks(ctx context.Context) []health.Check {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.d.Health.Checks(ctx, s.d.Store.Ping)
}

// handleHealthz is what the Docker health check calls.
// 200 = fine, 503 = at least one check is red (and which ones).
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	checks := s.checks(r.Context())
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if health.Healthy(checks) {
		fmt.Fprintln(w, "ok")
		return
	}
	var failing []string
	for _, c := range checks {
		if !c.OK {
			failing = append(failing, c.Name)
		}
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintln(w, "unhealthy: "+strings.Join(failing, ", "))
}

func (s *Server) handleCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Write(s.css)
}

func (s *Server) chatCounts(ctx context.Context) (store.ChatCounts, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if !s.cachedAt.IsZero() && time.Since(s.cachedAt) < countsCacheTTL {
		return s.cachedChats, s.cachedErr
	}
	s.cachedChats, s.cachedErr = s.d.Store.CountChats(ctx)
	s.cachedAt = time.Now()
	return s.cachedChats, s.cachedErr
}

type problemView struct {
	Time    string
	Level   string
	Message string
}

type indexView struct {
	Version  string
	Uptime   string
	Now      string
	Healthy  bool
	Checks   []health.Check
	Chats    store.ChatCounts
	ChatsOK  bool
	Problems []problemView
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	checks := s.checks(r.Context())
	chats, err := s.chatCounts(r.Context())

	view := indexView{
		Version: s.d.Version,
		Uptime:  formatUptime(s.d.Health.Uptime()),
		Now:     time.Now().In(s.d.Location).Format("02.01.2006 15:04:05"),
		Healthy: health.Healthy(checks),
		Checks:  checks,
		Chats:   chats,
		ChatsOK: err == nil,
	}
	for _, e := range s.d.Ring.Entries() {
		view.Problems = append(view.Problems, problemView{
			Time:    e.Time.In(s.d.Location).Format("02.01. 15:04:05"),
			Level:   e.Level.String(),
			Message: e.Message,
		})
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.index.Execute(w, view); err != nil {
		// Headers are already sent, so all that is left is to note it.
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

// formatUptime turns a duration into "2 Tage 3 Std 5 Min".
func formatUptime(d time.Duration) string {
	d = d.Round(time.Minute)
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days == 1:
		return fmt.Sprintf("1 Tag %d Std %d Min", hours, mins)
	case days > 1:
		return fmt.Sprintf("%d Tage %d Std %d Min", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%d Std %d Min", hours, mins)
	default:
		return fmt.Sprintf("%d Min", mins)
	}
}
