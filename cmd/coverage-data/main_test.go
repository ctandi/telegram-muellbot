package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
	"github.com/ctandi/telegram-muellbot/internal/streets"
)

// A cut-down source file in the real format: quoted junk names, one row per suburb,
// municipalities we do not want, and a street that crosses two postal codes.
const source = `Name,PostalCode,Locality,RegionalKey,Borough,Suburb
"""Alten Schmiedeplatz""",65599,Dornburg,06533004,Langendernbach,
Lister Meile,30161,Hannover,03241001,Mitte,Oststadt
Lister Meile,30161,Hannover,03241001,Mitte,Mitte
Lister Meile,30159,Hannover,03241001,Mitte,Mitte
Mühlenweg,30826,Garbsen,03241005,,
"Strasse, mit Komma",30826,Garbsen,03241005,,
Mühlenweg,20095,Hamburg,02000000,,
Kurzer Weg,1234,Hannover,03241001,,
,30159,Hannover,03241001,,
`

func testAreas() []coverage.Area {
	return []coverage.Area{
		{ID: "hannover", RegionalKeys: []string{"03241001"}},
		{ID: "garbsen", RegionalKeys: []string{"03241005"}},
	}
}

func TestBuild(t *testing.T) {
	rows, zips, err := build(strings.NewReader(source), testAreas())
	if err != nil {
		t.Fatal(err)
	}
	want := []row{
		{"Lister Meile", "30159", "Hannover", "03241001"},
		{"Lister Meile", "30161", "Hannover", "03241001"}, // the two suburb rows became one
		{"Mühlenweg", "30826", "Garbsen", "03241005"},
		{"Strasse, mit Komma", "30826", "Garbsen", "03241005"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v", rows)
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
	if got := strings.Join(zips["hannover"], ","); got != "30159,30161" {
		t.Errorf("hannover zips = %s", got)
	}
	if got := strings.Join(zips["garbsen"], ","); got != "30826" {
		t.Errorf("garbsen zips = %s", got)
	}
}

func TestBuildCleansQuotedNames(t *testing.T) {
	areas := []coverage.Area{{ID: "dornburg", RegionalKeys: []string{"06533004"}}}
	rows, _, err := build(strings.NewReader(source), areas)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "Alten Schmiedeplatz" {
		t.Errorf("rows = %+v", rows)
	}
}

func TestBuildErrors(t *testing.T) {
	if _, _, err := build(strings.NewReader("Foo,Bar\n1,2\n"), testAreas()); err == nil || !strings.Contains(err.Error(), "no column") {
		t.Errorf("missing columns: %v", err)
	}
	// An area whose key matches nothing is a typo in coverage.toml, not an empty area.
	areas := []coverage.Area{{ID: "nowhere", RegionalKeys: []string{"99999999"}}}
	if _, _, err := build(strings.NewReader(source), areas); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("unmatched key: %v", err)
	}
	// The same file with columns in another order and a BOM still works.
	reordered := "\ufeffRegionalKey,Name,PostalCode,Locality\n03241001,Lister Meile,30161,Hannover\n"
	rows, _, err := build(strings.NewReader(reordered), testAreas()[:1])
	if err != nil || len(rows) != 1 || rows[0].Name != "Lister Meile" {
		t.Errorf("reordered columns: %v %+v", err, rows)
	}
}

// The street file must be readable by the loader in internal/streets (they agree on the
// columns by position) and identical on every run.
func TestOutputRoundTripAndDeterminism(t *testing.T) {
	rows, zips, err := build(strings.NewReader(source), testAreas())
	if err != nil {
		t.Fatal(err)
	}
	var a, b bytes.Buffer
	if err := writeStreets(&a, rows); err != nil {
		t.Fatal(err)
	}
	if err := writeStreets(&b, rows); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Error("two runs gave different bytes")
	}

	zr, err := gzip.NewReader(&a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(zr.Comment, "ODbL") {
		t.Errorf("licence notice missing from the gzip header: %q", zr.Comment)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	ix, err := streets.LoadFrom(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	if ix.Len() != len(rows) {
		t.Errorf("loader read %d entries, wrote %d", ix.Len(), len(rows))
	}

	var z bytes.Buffer
	if err := writeZIPs(&z, testAreas(), zips); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ODbL", `hannover = ["30159", "30161"]`, `garbsen = ["30826"]`, "GENERATED"} {
		if !strings.Contains(z.String(), want) {
			t.Errorf("zips file lacks %q:\n%s", want, z.String())
		}
	}
}
