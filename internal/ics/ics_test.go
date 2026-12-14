package ics

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		berlin = time.FixedZone("CET", 3600) // tzdata missing on this machine: good enough for the test
	}
	tests := []struct {
		name string
		in   string
		loc  *time.Location
		want []Event
	}{
		{
			name: "aha style all-day event with a reminder inside",
			in: "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:abc\r\n" +
				"DTSTART;VALUE=DATE:20261217\r\nDTEND;VALUE=DATE:20261218\r\nSUMMARY:Restabfall *\r\n" +
				"BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Denk dran Restabfall\r\nTRIGGER:-PT6H\r\nEND:VALARM\r\n" +
				"END:VEVENT\r\nEND:VCALENDAR\r\n",
			want: []Event{{Day: "2026-12-17", AllDay: true, Summary: "Restabfall *", UID: "abc"}},
		},
		{
			name: "event description after the alarm is still the event's",
			in: "BEGIN:VEVENT\nDTSTART;VALUE=DATE:20270101\nBEGIN:VALARM\nDESCRIPTION:alarm\nEND:VALARM\n" +
				"DESCRIPTION:real\nSUMMARY:x\nEND:VEVENT\n",
			want: []Event{{Day: "2027-01-01", AllDay: true, Summary: "x", Description: "real"}},
		},
		{
			name: "LF only and a lone CR",
			in:   "BEGIN:VEVENT\rDTSTART:20261201\rSUMMARY:A\rEND:VEVENT\r",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "A"}},
		},
		{
			name: "folded line with space and tab",
			in:   "BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261201\nSUMMARY:Rest\n abfall\n\t und mehr\nEND:VEVENT\n",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "Restabfall und mehr"}},
		},
		{
			name: "escaped characters",
			in:   `BEGIN:VEVENT` + "\n" + `DTSTART;VALUE=DATE:20261201` + "\n" + `SUMMARY:a\, b\; c\\d\ne\Nf` + "\n" + `END:VEVENT` + "\n",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "a, b; c\\d\ne\nf"}},
		},
		{
			name: "umlauts in UTF-8",
			in:   "BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261201\nSUMMARY:Weihnachtsbäume\nEND:VEVENT\n",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "Weihnachtsbäume"}},
		},
		{
			name: "UTF-8 byte order mark and lower-case names",
			in:   "\xef\xbb\xbfbegin:vevent\ndtstart;value=date:20261201\nsummary:x\nend:vevent\n",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "x"}},
		},
		{
			name: "floating date-time keeps its civil day",
			in:   "BEGIN:VEVENT\nDTSTART:20261201T233000\nSUMMARY:x\nEND:VEVENT\n",
			loc:  berlin,
			want: []Event{{Day: "2026-12-01", Summary: "x"}},
		},
		{
			name: "TZID with a quoted colon in the parameter",
			in:   "BEGIN:VEVENT\nDTSTART;TZID=\"Europe/Berlin:x\":20261201T060000\nSUMMARY:x\nEND:VEVENT\n",
			want: []Event{{Day: "2026-12-01", Summary: "x"}},
		},
		{
			name: "UTC date-time is converted to the city's day",
			in:   "BEGIN:VEVENT\nDTSTART:20261201T233000Z\nSUMMARY:x\nEND:VEVENT\n",
			loc:  berlin,
			want: []Event{{Day: "2026-12-02", Summary: "x"}},
		},
		{
			name: "UTC date-time without a location stays UTC",
			in:   "BEGIN:VEVENT\nDTSTART:20261201T233000Z\nSUMMARY:x\nEND:VEVENT\n",
			want: []Event{{Day: "2026-12-01", Summary: "x"}},
		},
		{
			name: "event without DTSTART is skipped, the next one survives",
			in: "BEGIN:VEVENT\nSUMMARY:no date\nEND:VEVENT\n" +
				"BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261202\nSUMMARY:ok\nEND:VEVENT\n",
			want: []Event{{Day: "2026-12-02", AllDay: true, Summary: "ok"}},
		},
		{
			name: "impossible date is skipped",
			in:   "BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261340\nSUMMARY:x\nEND:VEVENT\n",
			want: nil,
		},
		{
			name: "missing END:VEVENT before the next event",
			in: "BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261201\nSUMMARY:a\n" +
				"BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261202\nSUMMARY:b\nEND:VEVENT\n",
			want: []Event{
				{Day: "2026-12-01", AllDay: true, Summary: "a"},
				{Day: "2026-12-02", AllDay: true, Summary: "b"},
			},
		},
		{
			name: "file cut off inside an event",
			in:   "BEGIN:VCALENDAR\nBEGIN:VEVENT\nDTSTART;VALUE=DATE:20261201\nSUMMARY:a",
			want: []Event{{Day: "2026-12-01", AllDay: true, Summary: "a"}},
		},
		{
			name: "properties outside any event are ignored",
			in:   "SUMMARY:stray\nDTSTART;VALUE=DATE:20261201\nBEGIN:VCALENDAR\nSUMMARY:stray2\nEND:VCALENDAR\n",
			want: nil,
		},
		{name: "empty", in: "", want: nil},
		{name: "not a calendar at all", in: "<html><body>Fehler 500</body></html>", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(strings.NewReader(tt.in), tt.loc)
			if err != nil {
				t.Fatalf("Parse returned an error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

func TestParseTooLarge(t *testing.T) {
	_, err := Parse(strings.NewReader(strings.Repeat("A", MaxInputBytes+1)), nil)
	if err != ErrTooLarge {
		t.Fatalf("got %v, want ErrTooLarge", err)
	}
}

// Garbage must never panic. These inputs are the awkward corners of the format.
var malformed = []string{
	"",
	"\n\n\n",
	":",
	";;;:",
	"BEGIN:",
	"END:VEVENT",
	"END:",
	"BEGIN:VEVENT",
	"BEGIN:VEVENT\nEND:VCALENDAR",
	"BEGIN:VEVENT\nDTSTART",
	"BEGIN:VEVENT\nDTSTART;:20261201\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART;VALUE=:\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART;VALUE=DATE:\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART:2026\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART:20261201T\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART;TZID=\"unterminated:2026\nEND:VEVENT",
	"BEGIN:VEVENT\nSUMMARY:ends with backslash\\\nEND:VEVENT",
	"\\",
	" folded line without a start\n continued",
	"\xff\xfe\x00BEGIN:VEVENT\x00\nDTSTART;VALUE=DATE:20261201\nEND:VEVENT",
	"BEGIN:VEVENT\nBEGIN:VEVENT\nBEGIN:VEVENT\nEND:VEVENT\nEND:VEVENT",
	strings.Repeat("BEGIN:VEVENT\n", 1000),
	strings.Repeat("x", 100000),
	"BEGIN:VEVENT\nDTSTART;VALUE=DATE:99999999\nEND:VEVENT",
	"BEGIN:VEVENT\nDTSTART:00000000T000000Z\nEND:VEVENT",
}

func TestMalformedNeverPanics(t *testing.T) {
	for i, in := range malformed {
		// ParseBytes has no error to return: reaching the end is the test.
		_ = ParseBytes([]byte(in), nil)
		_ = i
	}
}

// FuzzParse is run with its seeds by a normal "go test", and can be run for
// longer with: go test -fuzz=FuzzParse ./internal/ics
func FuzzParse(f *testing.F) {
	for _, in := range malformed {
		f.Add([]byte(in))
	}
	f.Add([]byte("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nDTSTART;VALUE=DATE:20261217\r\nSUMMARY:Restabfall *\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, e := range ParseBytes(data, time.UTC) {
			// Whatever the input was, a returned event always has a valid day.
			if _, err := time.Parse("2006-01-02", e.Day); err != nil {
				t.Fatalf("invalid day %q", e.Day)
			}
		}
	})
}
