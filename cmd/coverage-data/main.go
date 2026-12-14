// Command coverage-data is a developer tool (run it with `make coverage-data`). It is not
// part of the bot. It downloads the public OpenPLZ street list once, cuts out the
// municipalities that coverage.toml lists, and writes two small files that are committed
// to the repository (PLAN.md §3.6 and §3.9):
//
//	internal/streets/data/streets.csv.gz   the offline street index, embedded in the bot
//	internal/coverage/zips.gen.toml        area id -> postal codes
//
// Both come from the same source file, so the postal codes and the streets always agree.
// The output is sorted and the gzip header has no timestamp, so running the tool twice on
// the same input gives byte-identical files and `git diff` shows only real changes.
//
// Data: (c) OpenStreetMap contributors, ODbL 1.0, extracted by OpenPLZ
// (github.com/openpotato/openplzapi.data). The files we write are a derived database
// under the same licence; see internal/streets/data/README.md.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ctandi/telegram-muellbot/internal/coverage"
)

const sourceURL = "https://raw.githubusercontent.com/openpotato/openplzapi.data/main/src/de/osm/streets.csv"

// attribution is stored in the gzip header and in the generated TOML so the licence
// notice travels with the data even if somebody copies just the file.
const attribution = "Street data (c) OpenStreetMap contributors, ODbL 1.0, via OpenPLZ (openplzapi.data)"

// row is one street in one postal code.
type row struct {
	Name, ZIP, Municipality, RegionalKey string
}

func main() {
	cache := flag.String("cache", ".cache/streets.csv", "where the downloaded source file is kept (not committed)")
	refresh := flag.Bool("refresh", false, "download again even if the cache file exists")
	streetsOut := flag.String("streets-out", "internal/streets/data/streets.csv.gz", "output: street index")
	zipsOut := flag.String("zips-out", "internal/coverage/zips.gen.toml", "output: postal codes per area")
	flag.Parse()

	if err := run(*cache, *refresh, *streetsOut, *zipsOut); err != nil {
		fmt.Fprintln(os.Stderr, "coverage-data:", err)
		os.Exit(1)
	}
}

func run(cache string, refresh bool, streetsOut, zipsOut string) error {
	areas, err := coverage.Definitions()
	if err != nil {
		return err
	}
	if err := ensureDownloaded(cache, refresh); err != nil {
		return err
	}
	f, err := os.Open(cache)
	if err != nil {
		return err
	}
	defer f.Close()

	rows, zips, err := build(f, areas)
	if err != nil {
		return err
	}
	if err := writeAtomic(streetsOut, func(w io.Writer) error { return writeStreets(w, rows) }); err != nil {
		return err
	}
	if err := writeAtomic(zipsOut, func(w io.Writer) error { return writeZIPs(w, areas, zips) }); err != nil {
		return err
	}
	fmt.Printf("%d streets (name+postal code) for %d areas written\n", len(rows), len(areas))
	return nil
}

// ensureDownloaded fetches the 55 MB source file unless it is already cached. A normal
// run therefore needs no network, and the source server is not hit on every try.
func ensureDownloaded(path string, refresh bool) error {
	if _, err := os.Stat(path); err == nil && !refresh {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	fmt.Println("downloading", sourceURL)
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(sourceURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: %s", resp.Status)
	}
	// Written to a temp name first, so an interrupted download is never mistaken for a
	// complete cache file on the next run.
	return writeAtomic(path, func(w io.Writer) error {
		_, err := io.Copy(w, resp.Body)
		return err
	})
}

// build reads the source CSV and keeps the streets of the municipalities in areas.
// Header columns are looked up by name, not position, so a reordered source file still works.
func build(r io.Reader, areas []coverage.Area) ([]row, map[string][]string, error) {
	keyToAreas := map[string][]string{} // regional key -> area ids
	for _, a := range areas {
		for _, k := range a.RegionalKeys {
			keyToAreas[k] = append(keyToAreas[k], a.ID)
		}
	}

	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1 // tolerate odd rows; we check the columns we need ourselves
	cr.ReuseRecord = true
	header, err := cr.Read()
	if err != nil {
		return nil, nil, fmt.Errorf("reading header: %w", err)
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.TrimPrefix(h, "\ufeff")] = i // a UTF-8 BOM would hide the first column name
	}
	for _, need := range []string{"Name", "PostalCode", "Locality", "RegionalKey"} {
		if _, ok := col[need]; !ok {
			return nil, nil, fmt.Errorf("source file has no column %q (header: %v); did OpenPLZ change its format?", need, header)
		}
	}
	maxCol := max(col["Name"], col["PostalCode"], col["Locality"], col["RegionalKey"])

	seen := map[row]bool{} // the source has one row per suburb; we want one per (name, postal code)
	zipSets := map[string]map[string]bool{}
	var rows []row
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if len(rec) <= maxCol {
			continue
		}
		key := rec[col["RegionalKey"]]
		ids, ok := keyToAreas[key]
		if !ok {
			continue
		}
		rw := row{
			Name:         cleanName(rec[col["Name"]]),
			ZIP:          strings.TrimSpace(rec[col["PostalCode"]]),
			Municipality: strings.TrimSpace(rec[col["Locality"]]),
			RegionalKey:  key,
		}
		if rw.Name == "" || len(rw.ZIP) != 5 {
			continue
		}
		// Postal codes come from every row, even from duplicates, so no code is lost.
		for _, id := range ids {
			if zipSets[id] == nil {
				zipSets[id] = map[string]bool{}
			}
			zipSets[id][rw.ZIP] = true
		}
		if seen[rw] {
			continue
		}
		seen[rw] = true
		rows = append(rows, rw)
	}

	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.RegionalKey != b.RegionalKey {
			return a.RegionalKey < b.RegionalKey
		}
		if a.ZIP != b.ZIP {
			return a.ZIP < b.ZIP
		}
		return a.Name < b.Name
	})
	zips := map[string][]string{}
	for id, set := range zipSets {
		for z := range set {
			zips[id] = append(zips[id], z)
		}
		sort.Strings(zips[id])
	}
	for _, a := range areas {
		if len(zips[a.ID]) == 0 {
			return nil, nil, fmt.Errorf("area %q: no street found for its regional keys %v; check the keys in coverage.toml", a.ID, a.RegionalKeys)
		}
	}
	return rows, zips, nil
}

// cleanName removes stray spaces and quote marks. The source contains some names that are
// wrapped in quotes by OpenStreetMap mappers (""" 7 Berge """); they are not part of a name.
func cleanName(s string) string {
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(s), `"`))
}

// writeStreets writes the gzip-compressed index. Columns are: Name, ZIP, Municipality,
// RegionalKey (the loader in internal/streets reads them by position).
func writeStreets(w io.Writer, rows []row) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	// No ModTime (stays zero) -> same bytes on every run. The comment carries the licence notice.
	gz.Comment = attribution
	cw := csv.NewWriter(gz)
	if err := cw.Write([]string{"Name", "ZIP", "Municipality", "RegionalKey"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write([]string{r.Name, r.ZIP, r.Municipality, r.RegionalKey}); err != nil {
			return err
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return err
	}
	return gz.Close()
}

// writeZIPs writes zips.gen.toml in the order of coverage.toml.
func writeZIPs(w io.Writer, areas []coverage.Area, zips map[string][]string) error {
	var b bytes.Buffer
	b.WriteString("# GENERATED by `make coverage-data`. Do not edit by hand: changes are overwritten.\n")
	b.WriteString("# Postal codes per area, derived from the municipality keys in coverage.toml.\n")
	b.WriteString("# " + attribution + ".\n")
	b.WriteString("# Derived database, same licence: see internal/streets/data/README.md.\n\n[zips]\n")
	for _, a := range areas {
		quoted := make([]string, len(zips[a.ID]))
		for i, z := range zips[a.ID] {
			quoted[i] = `"` + z + `"`
		}
		fmt.Fprintf(&b, "%s = [%s]\n", a.ID, strings.Join(quoted, ", "))
	}
	_, err := w.Write(b.Bytes())
	return err
}

// writeAtomic writes to a temporary file next to the target and renames it, so a crash
// never leaves a half-written file that would later be embedded into the bot.
func writeAtomic(path string, fill func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename
	if err := fill(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// CreateTemp makes files 0600; committed files should be readable like any other.
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
