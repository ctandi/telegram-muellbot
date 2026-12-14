package aha

import (
	"reflect"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func TestClassify(t *testing.T) {
	tests := map[string]waste.Type{
		"Restabfall":                 waste.Residual,
		"Restabfall 660/1.100 Liter": waste.Residual,
		"Bioabfall":                  waste.Bio,
		"Papier":                     waste.Paper,
		"Papier 2":                   waste.Paper,
		"Leichtverpackungen":         waste.Packaging,
		"Weihnachtsbäume":            waste.ChristmasTree,
		"  restabfall ":              waste.Residual,
		"Sperrmüll":                  waste.Other,
		"Schadstoffmobil":            waste.Other,
		"":                           waste.Other,
		"Biologisch abbaubar":        waste.Other, // must not be mistaken for Bio by a loose "bio" prefix
	}
	for label, want := range tests {
		if got := classify(label); got != want {
			t.Errorf("classify(%q) = %v, want %v", label, got, want)
		}
	}
}

func TestSplitHolidayMark(t *testing.T) {
	tests := []struct {
		in      string
		label   string
		shifted bool
	}{
		{"Restabfall", "Restabfall", false},
		{"Restabfall *", "Restabfall", true},
		{"Papier *", "Papier", true},
		{"Restabfall 660/1.100 Liter *", "Restabfall 660/1.100 Liter", true},
		{"  Papier  ", "Papier", false},
		{"*", "", true},
		{"", "", false},
	}
	for _, tt := range tests {
		l, s := splitHolidayMark(tt.in)
		if l != tt.label || s != tt.shifted {
			t.Errorf("splitHolidayMark(%q) = %q, %v", tt.in, l, s)
		}
	}
}

func TestStreetsFromValues(t *testing.T) {
	got := streetsFromValues([]string{
		"02105@Opernplatz / Mitte@Mitte",
		"02799@Tiergartenstr.@", // no district
		"00001@Aachener Str. / Südstadt@Südstadt",
		"kaputt",         // no @ at all
		"123@nur ein At", // only one @
		"@Ohne Id@X",     // no id
		"456@@X",         // no name
	})
	want := []street{
		{ID: "02105", Name: "Opernplatz", Ortsteil: "Mitte", Value: "02105@Opernplatz / Mitte@Mitte"},
		{ID: "02799", Name: "Tiergartenstr.", Ortsteil: "", Value: "02799@Tiergartenstr.@"},
		{ID: "00001", Name: "Aachener Str.", Ortsteil: "Südstadt", Value: "00001@Aachener Str. / Südstadt@Südstadt"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
}

func TestParseStreetPage(t *testing.T) {
	values, err := parseStreetPage(file(t, "hannover_O_letter.html"))
	if err != nil {
		t.Fatal(err)
	}
	if len(values) < 50 {
		t.Fatalf("only %d streets", len(values))
	}
	found := false
	for _, v := range values {
		if v == "02105@Opernplatz / Mitte@Mitte" {
			found = true
		}
	}
	if !found {
		t.Error("Opernplatz missing")
	}
	// A page with the select but no options is an empty letter, not an error.
	v, err := parseStreetPage([]byte(`<select id="strasse"></select>`))
	if err != nil || len(v) != 0 {
		t.Errorf("empty letter: %v %v", v, err)
	}
	// A page without the select is a layout change.
	if _, err := parseStreetPage([]byte(`<html>nope</html>`)); err == nil {
		t.Error("expected an error")
	}
	if _, err := parseStreetPage(nil); err == nil {
		t.Error("expected an error for an empty page")
	}
}

func TestParseTableUnknownLabelNeverBreaks(t *testing.T) {
	html := `<form id="abfuhrkalender"></form>
	<table class="table table-abfuhr"><tbody>
	<tr><th>Wochentag</th><th>nächste Termine</th></tr>
	<tr><td colspan="3" class="bg-light p-2"><strong>Sperrmüll auf Abruf</strong></td></tr>
	<tr><td class="mobile_no"></td><td class="p-1">Montag, 04.01.2027 *<br>Montag, 18.01.2027<br>Freitag, 31.02.2027<br>kein Datum<br></td><td>1x</td></tr>
	<tr><td colspan="3" class="bg-light p-2"><img title="Bild-Titel"></td></tr>
	<tr><td class="p-1">Dienstag, 05.01.2027</td></tr>
	</tbody></table>`
	page, err := parseResultPage([]byte(html))
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.Pickup{
		{Day: "2027-01-04", Type: waste.Other, RawLabel: "Sperrmüll auf Abruf", Shifted: true},
		{Day: "2027-01-18", Type: waste.Other, RawLabel: "Sperrmüll auf Abruf"},
		{Day: "2027-01-05", Type: waste.Other, RawLabel: "Bild-Titel"}, // label falls back to the picture title
	}
	if !reflect.DeepEqual(page.Pickups, want) {
		t.Errorf("got %#v", page.Pickups)
	}
}

func TestMergePickups(t *testing.T) {
	in := []provider.Pickup{
		{Day: "2027-01-02", Type: waste.Paper, RawLabel: "Papier"},
		{Day: "2027-01-01", Type: waste.Residual, RawLabel: "Restabfall"},
		{Day: "2027-01-02", Type: waste.Paper, RawLabel: "Papier 2", Shifted: true}, // duplicate: first label wins, shifted is kept
		{Day: "2027-01-01", Type: waste.Other, RawLabel: "A"},
		{Day: "2027-01-01", Type: waste.Other, RawLabel: "B"}, // different unknown bin: kept
		{Day: "2027-01-01", Type: waste.Other, RawLabel: "A"}, // same unknown bin: merged
	}
	want := []provider.Pickup{
		{Day: "2027-01-01", Type: waste.Residual, RawLabel: "Restabfall"},
		{Day: "2027-01-01", Type: waste.Other, RawLabel: "A"},
		{Day: "2027-01-01", Type: waste.Other, RawLabel: "B"},
		{Day: "2027-01-02", Type: waste.Paper, RawLabel: "Papier", Shifted: true},
	}
	if got := mergePickups(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v", got)
	}
}

func TestParseResultPageLadeortDetails(t *testing.T) {
	page, err := parseResultPage(file(t, "hannover_opernplatz_1_search.html"))
	if err != nil {
		t.Fatal(err)
	}
	// Only the hidden input inside the search form counts. The result form further
	// down has "02105" without the number, and the table rows have empty ones.
	if len(page.Ladeorte) != 1 || page.Ladeorte[0].Value != "02105-0001 " {
		t.Errorf("ladeorte %#v", page.Ladeorte)
	}
	if !reflect.DeepEqual(page.ICalButtons, []string{"ICAL Jahresübersicht 2026"}) {
		t.Errorf("buttons %#v (the commented-out 2027 button must be ignored)", page.ICalButtons)
	}
	if len(page.Pickups) != 9 {
		t.Errorf("%d table dates", len(page.Pickups))
	}
}
