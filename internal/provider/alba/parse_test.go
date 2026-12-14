package alba

import (
	"reflect"
	"testing"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

func TestClassify(t *testing.T) {
	tests := map[string]waste.Type{
		"Restmüll Abholung":    waste.Residual,
		"Biotonne Abholung":    waste.Bio,
		"Altpapier Abholung":   waste.Paper,
		"LVP Abholung":         waste.Packaging,
		"  restmüll abholung ": waste.Residual,
		"Restmüll":             waste.Residual,
		"Restabfall 770 l":     waste.Residual,
		"Papier Abholung":      waste.Paper,
		"Gelbe Tonne Abholung": waste.Packaging,
		"Sperrmüll Abholung":   waste.Other,
		"Schadstoffmobil":      waste.Other,
		"LVPX":                 waste.Other, // not mistaken for LVP by a loose prefix
		"Biologisch":           waste.Other, // not mistaken for Bio
		"":                     waste.Other,
	}
	for label, want := range tests {
		if got := classify(label); got != want {
			t.Errorf("classify(%q) = %v, want %v", label, got, want)
		}
	}
}

func TestParseStreetListRecorded(t *testing.T) {
	got, err := parseStreetList(file(t, "ajaxlist_altstadtmarkt.html"))
	if err != nil || !reflect.DeepEqual(got, []string{"Altstadtmarkt"}) {
		t.Errorf("got %v %v", got, err)
	}
	// "No result" is an answer, not an error.
	got, err = parseStreetList(file(t, "ajaxlist_noresult.html"))
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf("got %#v %v", got, err)
	}
	// The street name is read from the link target, so "ß" survives (hand-made fixture).
	got, err = parseStreetList(file(t, "synthetic_ajaxlist_hauptstrasse.html"))
	if err != nil || !reflect.DeepEqual(got, []string{"Hauptstraße"}) {
		t.Errorf("got %v %v", got, err)
	}
}

func TestParseHouseNumbersRecorded(t *testing.T) {
	got, err := parseHouseNumbers(file(t, "hnrlist_altstadtmarkt.html"))
	if err != nil {
		t.Fatal(err)
	}
	var nrs []string
	for _, h := range got {
		if h.Street != "Altstadtmarkt" || h.Zusatz != "" {
			t.Errorf("unexpected entry %+v", h)
		}
		nrs = append(nrs, h.Nr)
	}
	if want := []string{"1", "7", "8", "10", "11", "12", "13"}; !reflect.DeepEqual(nrs, want) {
		t.Errorf("numbers %v", nrs)
	}
	// Suffixes live in the link target (hand-made fixture).
	got, err = parseHouseNumbers(file(t, "synthetic_hnrlist_hauptstrasse.html"))
	if err != nil || len(got) != 4 || got[1] != (houseNumber{Street: "Hauptstraße", Nr: "12", Zusatz: "a"}) {
		t.Errorf("got %+v %v", got, err)
	}
}

func TestParseICSRecorded(t *testing.T) {
	berlin, _ := time.LoadLocation("Europe/Berlin")
	raw, err := parseICS(file(t, "altstadtmarkt_7_2026.ics"), berlin)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 143 {
		t.Errorf("%d events, the file has 143", len(raw))
	}
	merged := mergePickups(raw)
	if len(merged) != 91 {
		t.Errorf("%d after deduplication, want 91", len(merged))
	}
	if _, err := parseICS([]byte("<html></html>"), berlin); err == nil {
		t.Error("HTML is not a calendar")
	}
}

func TestMergePickups(t *testing.T) {
	in := []provider.Pickup{
		{Day: "2026-02-03", Type: waste.Paper, RawLabel: "Altpapier Abholung"},
		{Day: "2026-02-02", Type: waste.Residual, RawLabel: "Restmüll Abholung"},
		{Day: "2026-02-02", Type: waste.Residual, RawLabel: "Restmüll Abholung"},
		{Day: "2026-02-02", Type: waste.Other, RawLabel: "A"},
		{Day: "2026-02-02", Type: waste.Other, RawLabel: "B"},
		{Day: "2026-02-02", Type: waste.Other, RawLabel: "A"},
	}
	want := []provider.Pickup{
		{Day: "2026-02-02", Type: waste.Residual, RawLabel: "Restmüll Abholung"},
		{Day: "2026-02-02", Type: waste.Other, RawLabel: "A"},
		{Day: "2026-02-02", Type: waste.Other, RawLabel: "B"},
		{Day: "2026-02-03", Type: waste.Paper, RawLabel: "Altpapier Abholung"},
	}
	if got := mergePickups(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}
