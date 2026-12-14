package health

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Entry is one remembered log line for the status page ("recent problems").
type Entry struct {
	Time    time.Time
	Level   slog.Level
	Message string // the message plus its key=value details
}

// Ring remembers the newest warnings and errors. It's a fixed-size buffer:
// when it is full, the oldest entry is overwritten.
type Ring struct {
	mu      sync.Mutex
	entries []Entry
	next    int // where the next entry goes
	full    bool
}

// NewRing creates a buffer for the last n entries (PLAN.md: 50).
func NewRing(n int) *Ring {
	return &Ring{entries: make([]Entry, n)}
}

// Add stores an entry.
func (r *Ring) Add(e Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[r.next] = e
	r.next = (r.next + 1) % len(r.entries)
	if r.next == 0 {
		r.full = true
	}
}

// Entries returns the stored entries, newest first.
func (r *Ring) Entries() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.next
	if r.full {
		n = len(r.entries)
	}
	out := make([]Entry, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, r.entries[(r.next-i+len(r.entries))%len(r.entries)])
	}
	return out
}

// NewLogger builds the program's logger: JSON lines to w, WARN and ERROR lines
// also copied into ring, and every secret masked before anything is written.
//
// Why masking: Go's network errors contain the full request URL, and Telegram
// puts the bot token into every URL. Without this, a failed request would
// write the token into the logs and onto the status page, which has no login.
func NewLogger(w io.Writer, level slog.Level, ring *Ring, secrets ...string) *slog.Logger {
	var h slog.Handler = slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})
	h = &ringHandler{next: h, ring: ring}
	h = &redactHandler{next: h, secrets: secrets}
	return slog.New(h)
}

// ---- redaction ----------------------------------------------------------

type redactHandler struct {
	next    slog.Handler
	secrets []string
}

func (h *redactHandler) redact(s string) string {
	for _, secret := range h.secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[geheim]")
		}
	}
	return s
}

func (h *redactHandler) redactAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, h.redact(v.String()))
	case slog.KindGroup:
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, ga := range group {
			out[i] = h.redactAttr(ga)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	case slog.KindAny:
		// Errors and other objects: look at their text, and only convert them
		// if they actually contain a secret (so normal values keep their type).
		text := fmt.Sprint(v.Any())
		if red := h.redact(text); red != text {
			return slog.String(a.Key, red)
		}
	}
	return a
}

func (h *redactHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *redactHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, h.redact(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(h.redactAttr(a))
		return true
	})
	return h.next.Handle(ctx, clean)
}

func (h *redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = h.redactAttr(a)
	}
	return &redactHandler{next: h.next.WithAttrs(clean), secrets: h.secrets}
}

func (h *redactHandler) WithGroup(name string) slog.Handler {
	return &redactHandler{next: h.next.WithGroup(name), secrets: h.secrets}
}

// ---- ring buffer --------------------------------------------------------

type ringHandler struct {
	next   slog.Handler
	ring   *Ring
	attrs  []slog.Attr // attributes added through logger.With(...)
	groups []string
}

func (h *ringHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.next.Enabled(ctx, l)
}

func (h *ringHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn && h.ring != nil {
		var b strings.Builder
		b.WriteString(r.Message)
		prefix := strings.Join(h.groups, ".")
		write := func(a slog.Attr) {
			key := a.Key
			if prefix != "" {
				key = prefix + "." + key
			}
			fmt.Fprintf(&b, " %s=%v", key, a.Value.Resolve())
		}
		for _, a := range h.attrs {
			write(a)
		}
		r.Attrs(func(a slog.Attr) bool { write(a); return true })
		h.ring.Add(Entry{Time: r.Time, Level: r.Level, Message: b.String()})
	}
	return h.next.Handle(ctx, r)
}

func (h *ringHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &ringHandler{
		next:   h.next.WithAttrs(attrs),
		ring:   h.ring,
		attrs:  append(append([]slog.Attr(nil), h.attrs...), attrs...),
		groups: h.groups,
	}
}

func (h *ringHandler) WithGroup(name string) slog.Handler {
	return &ringHandler{
		next:   h.next.WithGroup(name),
		ring:   h.ring,
		attrs:  h.attrs,
		groups: append(append([]string(nil), h.groups...), name),
	}
}
