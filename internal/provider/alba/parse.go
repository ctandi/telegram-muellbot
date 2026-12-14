package alba

import (
	"bytes"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/ctandi/telegram-muellbot/internal/ics"
	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// Everything that reads ALBA's HTML or ICS is in this file. It works on bytes
// only and has fixture tests. A layout change must end as ErrUnexpectedPage
// (loud), never as an empty result (silent): an empty street list would look
// like "street unknown" and an empty calendar like "no pickups".

// paramPrefix is the TYPO3 extension name that wraps every request parameter,
// e.g. tx_mfabfallkalender_mfabfallkalender[mf-trash-hausnr]=7.
const paramPrefix = "tx_mfabfallkalender_mfabfallkalender"

// noMatchText is the sentence ALBA shows when a search has no result. Seen live
// (2026-12-14) as "Leider wurde keine passende Adresse gefunden."
const noMatchText = "keine passende adresse"

// houseNumber is one entry of a street's house-number list.
type houseNumber struct {
	Street string // the street as ALBA spells it (taken from the link, so it is exactly what ALBA wants back)
	Nr     string // "7"
	Zusatz string // "a" (may be empty)
}

// linkParam reads one request parameter out of a link like
// "/service/...html?tx_mfabfallkalender_mfabfallkalender%5Bmf-trash-hausnr%5D=7&...".
func linkParam(href, name string) string {
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	return u.Query().Get(paramPrefix + "[" + name + "]")
}

// listPage parses the common frame of the two list answers. ALBA answers with a
// complete HTML page, not a fragment; the part we need sits in
// <div class="tx-mf-abfallkalender">. noMatch is true for the "no address found"
// message.
func listPage(body []byte) (doc *goquery.Document, noMatch bool, err error) {
	doc, err = goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, false, fmt.Errorf("alba: page unreadable: %w", ErrUnexpectedPage)
	}
	box := doc.Find("div.tx-mf-abfallkalender")
	if box.Length() == 0 {
		return nil, false, fmt.Errorf("alba: calendar box not found: %w", ErrUnexpectedPage)
	}
	noMatch = strings.Contains(strings.ToLower(strings.Join(strings.Fields(box.Text()), " ")), noMatchText)
	return doc, noMatch, nil
}

// parseStreetList returns the street names of an ajaxlist answer, each once and in
// ALBA's order. "No match" is a valid, empty answer. A page that has neither links
// nor that message is an error (layout changed).
func parseStreetList(body []byte) ([]string, error) {
	doc, noMatch, err := listPage(body)
	if err != nil {
		return nil, err
	}
	names := []string{}
	seen := map[string]bool{}
	doc.Find("a.mf-trash-street").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		name := linkParam(href, "mf-trash-strasse")
		if name == "" {
			name = strings.Join(strings.Fields(a.Text()), " ")
		}
		if name != "" && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	})
	if len(names) == 0 && !noMatch {
		return nil, fmt.Errorf("alba: street list not found: %w", ErrUnexpectedPage)
	}
	return names, nil
}

// parseHouseNumbers returns the entries of an hnrlist answer. The number and its
// suffix are only in the link's query string (the link text is a display label).
func parseHouseNumbers(body []byte) ([]houseNumber, error) {
	doc, noMatch, err := listPage(body)
	if err != nil {
		return nil, err
	}
	out := []houseNumber{}
	seen := map[houseNumber]bool{}
	doc.Find("a.mf-trash-street-nr").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		h := houseNumber{
			Street: linkParam(href, "mf-trash-strasse"),
			Nr:     strings.TrimSpace(linkParam(href, "mf-trash-hausnr")),
			Zusatz: strings.TrimSpace(linkParam(href, "mf-trash-hausnrzusatz")),
		}
		if h.Nr == "" || h.Street == "" || seen[h] {
			return
		}
		seen[h] = true
		out = append(out, h)
	})
	if len(out) == 0 && !noMatch {
		return nil, fmt.Errorf("alba: house number list not found: %w", ErrUnexpectedPage)
	}
	return out, nil
}

// parseICS reads one year's calendar. Every event has the label "<bin> Abholung".
func parseICS(raw []byte, loc *time.Location) ([]provider.Pickup, error) {
	if !bytes.Contains(raw, []byte("BEGIN:VCALENDAR")) {
		return nil, fmt.Errorf("alba: answer is not a calendar: %w", ErrUnexpectedPage)
	}
	events, err := ics.Parse(bytes.NewReader(raw), loc)
	if err != nil {
		return nil, fmt.Errorf("alba: calendar unreadable: %w", err)
	}
	out := make([]provider.Pickup, 0, len(events))
	for _, e := range events {
		label := strings.Join(strings.Fields(e.Summary), " ")
		if label == "" {
			continue
		}
		out = append(out, provider.Pickup{Day: e.Day, Type: classify(label), RawLabel: label})
	}
	return out, nil
}

// classify maps ALBA's label ("Restmüll Abholung") to our waste type. It looks at
// the start of the label, so a changed suffix or an added container size does not
// matter. Anything unknown becomes Other; the caller keeps the raw label, so a
// new kind of pickup never breaks the adapter.
func classify(label string) waste.Type {
	l := strings.ToLower(strings.TrimSpace(label))
	switch {
	case strings.HasPrefix(l, "restmüll"), strings.HasPrefix(l, "restmuell"), strings.HasPrefix(l, "restabfall"):
		return waste.Residual
	case strings.HasPrefix(l, "biotonne"), strings.HasPrefix(l, "bioabfall"), strings.HasPrefix(l, "bio "), l == "bio":
		return waste.Bio
	case strings.HasPrefix(l, "altpapier"), strings.HasPrefix(l, "papier"):
		return waste.Paper
	case l == "lvp" || strings.HasPrefix(l, "lvp "), strings.HasPrefix(l, "gelbe"), strings.HasPrefix(l, "leichtverpackung"):
		return waste.Packaging
	}
	return waste.Other
}

// mergePickups removes duplicates and sorts. ALBA writes one event per container,
// so a household with two residual-waste bins gets every date twice (seen live:
// 143 events, 91 different days/types). Two unknown bins stay apart by label so
// they do not swallow each other.
func mergePickups(in []provider.Pickup) []provider.Pickup {
	type key struct {
		day   string
		typ   waste.Type
		other string
	}
	seen := map[key]bool{}
	var out []provider.Pickup
	for _, p := range in {
		k := key{day: p.Day, typ: p.Type}
		if p.Type == waste.Other {
			k.other = p.RawLabel
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Day != out[j].Day {
			return out[i].Day < out[j].Day
		}
		return out[i].Type < out[j].Type
	})
	return out
}
