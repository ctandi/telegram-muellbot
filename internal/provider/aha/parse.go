package aha

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/ctandi/telegram-muellbot/internal/provider"
	"github.com/ctandi/telegram-muellbot/internal/waste"
)

// The HTML of this website changed several times in the past (PLAN.md §3.4), so
// everything that reads it is in this file, works on bytes only and has fixture
// tests. A layout change must end as ErrUnexpectedPage (loud), never as an empty
// result (silent).

// street is one entry of aha's street list.
type street struct {
	ID       string // "02105"
	Name     string // "Opernplatz": the label without the district
	Ortsteil string // "Mitte" (may be empty)
	Value    string // the complete option value, sent back as the "strasse" form field
}

// parseStreetPage returns the raw option values of <select id="strasse">.
// A page without that select is an error (layout changed); a select without
// options is a legitimate empty letter.
func parseStreetPage(body []byte) ([]string, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("aha: street page unreadable: %w", ErrUnexpectedPage)
	}
	sel := doc.Find("select#strasse")
	if sel.Length() == 0 {
		return nil, fmt.Errorf("aha: street list not found: %w", ErrUnexpectedPage)
	}
	values := []string{}
	sel.Find("option").Each(func(_ int, o *goquery.Selection) {
		if v, ok := o.Attr("value"); ok && strings.TrimSpace(v) != "" {
			values = append(values, v)
		}
	})
	return values, nil
}

// streetsFromValues splits "ID@Label@Ortsteil". The label may contain " / Ortsteil"
// at its end, which is cut off so the name is just the street. Values that do not
// have the three parts are ignored: one odd entry must not hide the others.
func streetsFromValues(values []string) []street {
	out := make([]street, 0, len(values))
	for _, v := range values {
		id, rest, ok := strings.Cut(v, "@")
		if !ok {
			continue
		}
		i := strings.LastIndex(rest, "@")
		if i < 0 {
			continue
		}
		label, ortsteil := strings.TrimSpace(rest[:i]), strings.TrimSpace(rest[i+1:])
		name := label
		if ortsteil != "" {
			name = strings.TrimSpace(strings.TrimSuffix(label, "/ "+ortsteil))
		}
		if id == "" || name == "" {
			continue
		}
		out = append(out, street{ID: id, Name: name, Ortsteil: ortsteil, Value: v})
	}
	return out
}

// ladeort is one collection point offered by the website.
type ladeort struct {
	Value string // exact value, trailing space kept
	Label string // text for the button
}

// resultPage is what a POST of the search form returns.
type resultPage struct {
	Ladeorte    []ladeort
	Pickups     []provider.Pickup // the "next three dates per bin" table
	ICalButtons []string          // values of the buttons name="ical" (they contain the year)
}

func parseResultPage(body []byte) (*resultPage, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("aha: result page unreadable: %w", ErrUnexpectedPage)
	}
	form := doc.Find("form#abfuhrkalender")
	if form.Length() == 0 {
		return nil, fmt.Errorf("aha: search form not found: %w", ErrUnexpectedPage)
	}
	page := &resultPage{}

	// Several collection points: a select. One: a hidden input. None: neither.
	form.Find(`select[name="ladeort"] option`).Each(func(_ int, o *goquery.Selection) {
		v, ok := o.Attr("value")
		if !ok || strings.TrimSpace(v) == "" {
			return // placeholder like "Bitte wählen"
		}
		page.Ladeorte = append(page.Ladeorte, ladeort{Value: v, Label: cleanSpace(o.Text())})
	})
	if len(page.Ladeorte) == 0 {
		form.Find(`input[name="ladeort"]`).Each(func(_ int, in *goquery.Selection) {
			v, _ := in.Attr("value")
			if strings.TrimSpace(v) == "" {
				return
			}
			page.Ladeorte = append(page.Ladeorte, ladeort{Value: v, Label: cleanSpace(in.Parent().Text())})
		})
	}

	doc.Find(`button[name="ical"]`).Each(func(_ int, b *goquery.Selection) {
		if v, ok := b.Attr("value"); ok && strings.TrimSpace(v) != "" {
			page.ICalButtons = append(page.ICalButtons, v)
		}
	})

	page.Pickups = parseTable(doc)
	return page, nil
}

// dateInText finds "Donnerstag, 17.12.2026" or "Mittwoch, 23.12.2026 *".
var dateInText = regexp.MustCompile(`(\d{1,2})\.(\d{1,2})\.(\d{4})(\s*\*)?`)

// parseTable reads table.table-abfuhr. The rows come in pairs: a grey header row with
// the bin's name, then a row whose cell holds the next dates separated by <br>.
// Each date is its own text node, so the " *" after a date belongs to that date.
func parseTable(doc *goquery.Document) []provider.Pickup {
	var out []provider.Pickup
	label := ""
	doc.Find("table.table-abfuhr tr").Each(func(_ int, tr *goquery.Selection) {
		if head := tr.Find("td.bg-light"); head.Length() > 0 {
			label = tableLabel(head)
			return
		}
		if label == "" {
			return
		}
		tr.Find("td").Each(func(_ int, td *goquery.Selection) {
			td.Contents().Each(func(_ int, n *goquery.Selection) {
				if goquery.NodeName(n) != "#text" {
					return
				}
				for _, m := range dateInText.FindAllStringSubmatch(n.Text(), -1) {
					day, ok := civilDay(m[3], m[2], m[1])
					if !ok {
						continue
					}
					out = append(out, provider.Pickup{
						Day:      day,
						Type:     classify(label),
						RawLabel: label,
						Shifted:  strings.Contains(m[4], "*"),
					})
				}
			})
		})
	})
	return out
}

// tableLabel is the bin name of a header row: the first <strong>. The picture's
// title is the fallback. (The REMONDIS note sits in a <div> in the same cell; it is
// not part of the name.)
func tableLabel(head *goquery.Selection) string {
	if s := cleanSpace(head.Find("strong").First().Text()); s != "" {
		return s
	}
	t, _ := head.Find("img").First().Attr("title")
	return cleanSpace(t)
}

func civilDay(y, m, d string) (string, bool) {
	yy, _ := strconv.Atoi(y)
	mm, _ := strconv.Atoi(m)
	dd, _ := strconv.Atoi(d)
	t := time.Date(yy, time.Month(mm), dd, 0, 0, 0, 0, time.UTC)
	if t.Year() != yy || int(t.Month()) != mm || t.Day() != dd { // e.g. 31.02. rolls over
		return "", false
	}
	return t.Format("2006-01-02"), true
}

func cleanSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// splitHolidayMark removes the trailing " *" that aha puts behind a date moved by a
// public holiday and reports whether it was there.
func splitHolidayMark(s string) (label string, shifted bool) {
	s = cleanSpace(s)
	if strings.HasSuffix(s, "*") {
		return strings.TrimSpace(strings.TrimSuffix(s, "*")), true
	}
	return s, false
}

// classify maps aha's label to our waste type. It looks at the start of the label
// because aha appends container sizes or counters ("Restabfall 660/1.100 Liter",
// "Papier 2"). Anything unknown becomes Other; the caller keeps the raw label.
func classify(label string) waste.Type {
	l := strings.ToLower(strings.TrimSpace(label))
	switch {
	case strings.HasPrefix(l, "restabfall"), strings.HasPrefix(l, "restmüll"):
		return waste.Residual
	case strings.HasPrefix(l, "bioabfall"), strings.HasPrefix(l, "biotonne"), strings.HasPrefix(l, "bio "), l == "bio":
		return waste.Bio
	case strings.HasPrefix(l, "papier"), strings.HasPrefix(l, "altpapier"):
		return waste.Paper
	// "Die Abfuhr der Gelben Tonne erfolgt durch REMONDIS": the dates are still aha's
	// own and exact (PLAN.md §3.8), so they are Packaging like everywhere else.
	case strings.HasPrefix(l, "leichtverpackung"), strings.HasPrefix(l, "gelbe"):
		return waste.Packaging
	case strings.HasPrefix(l, "weihnachtsbaum"), strings.HasPrefix(l, "weihnachtsbäume"):
		return waste.ChristmasTree
	}
	return waste.Other
}

// mergePickups removes duplicates (same day and bin type) and sorts. The first
// entry for a day wins, except that Shifted is true if any source said so.
func mergePickups(in []provider.Pickup) []provider.Pickup {
	type key struct {
		day   string
		typ   waste.Type
		other string // Other types stay apart by label so two unknown bins don't swallow each other
	}
	idx := map[key]int{}
	var out []provider.Pickup
	for _, p := range in {
		k := key{day: p.Day, typ: p.Type}
		if p.Type == waste.Other {
			k.other = p.RawLabel
		}
		if i, ok := idx[k]; ok {
			out[i].Shifted = out[i].Shifted || p.Shifted
			continue
		}
		idx[k] = len(out)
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
