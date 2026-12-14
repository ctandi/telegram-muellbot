// Package ics reads the small part of the iCalendar format (RFC 5545) that waste
// collection websites deliver: calendar events with a start day, a title and a
// description. It is deliberately forgiving. A calendar that comes from a city
// website can contain odd or broken lines, and one bad line must never take the
// bot down or hide the other, good events. So the parser never panics and skips
// what it does not understand instead of failing.
//
// Things it handles: CRLF, LF and CR line ends, folded lines (a line that
// continues on the next line after a space or tab), escaped characters in text
// (\n \, \; \\), parameters with quotes (DTSTART;TZID="x:y":...), all-day dates
// (VALUE=DATE) and date-times, and nested components (the reminder inside an
// event, VALARM, has its own DESCRIPTION that must not overwrite the event's).
// Recurrence rules (RRULE) are NOT expanded: aha lists every single day.
package ics

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"time"
)

// MaxInputBytes protects against a website that answers with something huge.
// A real yearly waste calendar is a few kilobytes.
const MaxInputBytes = 4 << 20

// ErrTooLarge is returned when the input is bigger than MaxInputBytes.
var ErrTooLarge = errors.New("ics: input too large")

// Event is one VEVENT.
type Event struct {
	Day         string // the civil day the event starts, "YYYY-MM-DD"
	AllDay      bool   // true for VALUE=DATE (no clock time)
	Summary     string // SUMMARY, unescaped
	Description string // DESCRIPTION of the event itself, unescaped
	UID         string
}

// Parse reads an iCalendar stream and returns its events in file order.
// loc is only used for date-times written in UTC ("...Z"): they are converted to
// loc so the civil day matches the wall clock of the city. nil means UTC.
// Events without a usable DTSTART are skipped. The only errors are a read
// error and ErrTooLarge.
func Parse(r io.Reader, loc *time.Location) ([]Event, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxInputBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxInputBytes {
		return nil, ErrTooLarge
	}
	return ParseBytes(data, loc), nil
}

// ParseBytes is Parse for data that is already in memory. It cannot fail.
func ParseBytes(data []byte, loc *time.Location) []Event {
	if loc == nil {
		loc = time.UTC
	}
	var (
		events []Event
		stack  []string // names of the open components, e.g. VCALENDAR, VEVENT, VALARM
		cur    *Event
		start  bool // true once a usable DTSTART was seen for cur
	)
	for _, line := range unfold(data) {
		name, params, value, ok := splitLine(line)
		if !ok {
			continue
		}
		switch name {
		case "BEGIN":
			comp := strings.ToUpper(strings.TrimSpace(value))
			stack = append(stack, comp)
			if comp == "VEVENT" {
				// A new event while the previous one was never closed: keep the
				// previous one if it is usable, then start fresh.
				if cur != nil && start {
					events = append(events, *cur)
				}
				cur = &Event{}
				start = false
			}
			continue
		case "END":
			comp := strings.ToUpper(strings.TrimSpace(value))
			// Pop up to the matching BEGIN. A calendar with a missing END must not
			// leave us stuck inside one component for the rest of the file.
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i] == comp {
					closed := stack[i:]
					stack = stack[:i]
					// Either the VEVENT itself ends, or an outer END closes a VEVENT
					// that never had its own END.
					if cur != nil && containsVEvent(closed) {
						if start {
							events = append(events, *cur)
						}
						cur = nil
					}
					break
				}
			}
			continue
		}
		// Properties only count when the innermost open component is the VEVENT
		// itself, not a VALARM or similar inside it.
		if cur == nil || len(stack) == 0 || stack[len(stack)-1] != "VEVENT" {
			continue
		}
		switch name {
		case "DTSTART":
			if day, allDay, ok := parseDay(params, value, loc); ok {
				cur.Day, cur.AllDay, start = day, allDay, true
			}
		case "SUMMARY":
			cur.Summary = unescape(value)
		case "DESCRIPTION":
			cur.Description = unescape(value)
		case "UID":
			cur.UID = strings.TrimSpace(value)
		}
	}
	// A file cut off in the middle of an event: keep what is complete enough.
	if cur != nil && start {
		events = append(events, *cur)
	}
	return events
}

func containsVEvent(names []string) bool {
	for _, n := range names {
		if n == "VEVENT" {
			return true
		}
	}
	return false
}

// unfold splits the data into logical lines. RFC 5545 folds long lines by
// inserting a line break plus one space or tab. Real files mix CRLF, LF and
// sometimes a lone CR, so all three are accepted.
func unfold(data []byte) []string {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // UTF-8 byte order mark
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	data = bytes.ReplaceAll(data, []byte("\r"), []byte("\n"))
	var lines []string
	var cur strings.Builder
	have := false
	for _, raw := range bytes.Split(data, []byte("\n")) {
		s := strings.ToValidUTF8(string(raw), "�")
		if len(s) > 0 && (s[0] == ' ' || s[0] == '\t') && have {
			cur.WriteString(s[1:])
			continue
		}
		if have {
			lines = append(lines, cur.String())
		}
		cur.Reset()
		cur.WriteString(s)
		have = true
	}
	if have {
		lines = append(lines, cur.String())
	}
	return lines
}

// splitLine splits "NAME;PARAM=x;PARAM2=\"a:b\":value" into its parts. The colon
// that ends the name and parameters is the first one outside double quotes.
func splitLine(line string) (name string, params map[string]string, value string, ok bool) {
	inQuote := false
	colon := -1
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case ':':
			if !inQuote {
				colon = i
			}
		}
		if colon >= 0 {
			break
		}
	}
	if colon <= 0 {
		return "", nil, "", false
	}
	head, value := line[:colon], line[colon+1:]
	parts := splitOutsideQuotes(head, ';')
	name = strings.ToUpper(strings.TrimSpace(parts[0]))
	if name == "" {
		return "", nil, "", false
	}
	params = map[string]string{}
	for _, p := range parts[1:] {
		k, v, found := strings.Cut(p, "=")
		if !found {
			continue
		}
		params[strings.ToUpper(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"`)
	}
	return name, params, value, true
}

func splitOutsideQuotes(s string, sep byte) []string {
	var out []string
	inQuote := false
	last := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case sep:
			if !inQuote {
				out = append(out, s[last:i])
				last = i + 1
			}
		}
	}
	return append(out, s[last:])
}

// parseDay reads a DTSTART value: "20261217" (all day) or "20261217T060000",
// optionally with a trailing Z for UTC.
func parseDay(params map[string]string, value string, loc *time.Location) (day string, allDay, ok bool) {
	v := strings.TrimSpace(value)
	if strings.EqualFold(params["VALUE"], "DATE") || len(v) == 8 {
		t, err := time.Parse("20060102", v)
		if err != nil {
			return "", false, false
		}
		return t.Format("2006-01-02"), true, true
	}
	layout := "20060102T150405"
	if strings.HasSuffix(v, "Z") || strings.HasSuffix(v, "z") {
		t, err := time.Parse(layout+"Z", strings.ToUpper(v))
		if err != nil {
			return "", false, false
		}
		return t.In(loc).Format("2006-01-02"), false, true
	}
	// Floating time or one with a TZID: the clock reading is already the local
	// one, so the date part is the civil day we want.
	t, err := time.Parse(layout, v)
	if err != nil {
		return "", false, false
	}
	return t.Format("2006-01-02"), false, true
}

// unescape undoes the TEXT escaping of RFC 5545.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 'n', 'N':
				b.WriteByte('\n')
			default: // \\ \, \; and anything unknown: just the character itself
				b.WriteByte(s[i])
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
