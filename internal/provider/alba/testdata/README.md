# Test data for the ALBA Braunschweig adapter

Recorded from https://alba-bs.de/service/abfuhrtermine/ajax-kalender.html on **2026-12-14**
with `curl` (not with the adapter), by hand, **6 requests in total with at least 60 seconds
between them**, because `robots.txt` asks for `Crawl-delay: 240`. Tests never touch the
network; they serve these files from a local test server.

The recorded requests (all GET, parameters wrapped as
`tx_mfabfallkalender_mfabfallkalender[...]`, no cHash, User-Agent of the bot):

| File | Request | What it shows |
|---|---|---|
| `robots.txt` | `/robots.txt` | the crawl delay (240 s) |
| `ajaxlist_altstadtmarkt.html` | `action=ajaxlist`, `mf-trash-search=Altstadtmarkt` | a full HTML page; one street link `a.mf-trash-street` |
| `hnrlist_altstadtmarkt.html` | `action=hnrlist`, `mf-trash-strasse=Altstadtmarkt` | house numbers 1, 7, 8, 10, 11, 12, 13 as `a.mf-trash-street-nr`; number and suffix are only in the link's query string |
| `ajaxlist_noresult.html` | `action=ajaxlist`, `mf-trash-search=Xyzqwv` | "Leider wurde keine passende Adresse gefunden." |
| `altstadtmarkt_7_2026.ics` | `action=makeical`, street, `hausnr=7`, empty `hausnrzusatz`, `thisyear=2026` | the ICS: LF line ends, no UID, DTEND = DTSTART, 143 events of which 91 are different (two residual-waste bins) |
| `altstadtmarkt_7_2027.ics` | same, `thisyear=2027` | ALBA already delivered 2027 on 2026-12-14 (143 events again) |

The cHash that ALBA's own links carry is not needed: `hnrlist` and `makeical` worked without it.

Only a PUBLIC address is used: **Altstadtmarkt 7, 38100 Braunschweig** (a house number that
exists in ALBA's list, at the old market in the city centre). It looks like a commercial address with big
containers (550 l and 770 l residual-waste, 1100 l LVP). It has no organic-waste ("Biotonne") bin, so
the recorded ICS contains only "Restmüll Abholung" (104 events, two bins, weekly),
"Altpapier Abholung" (13, every 28 days) and "LVP Abholung" (26, every 14 days).

## Hand-written files (`synthetic_*`)

Not recorded, but built with the same HTML structure as the recorded pages and reduced to the
calendar box. They exist because the recorded address cannot show these cases, and asking ALBA
for more would break the crawl delay. They contain made-up data, no real people or addresses:

| File | Used for |
|---|---|
| `synthetic_ajaxlist_hauptstrasse.html`, `synthetic_hnrlist_hauptstrasse.html` | a street that ALBA spells "Hauptstraße" while OpenStreetMap writes "Hauptstr."; house numbers 12, 12a, 12b, 14 (suffix handling) |
| `synthetic_ajaxlist_ambiguous.html`, `synthetic_hnrlist_bahnhofstr.html`, `synthetic_hnrlist_bahnhofstrasse.html` | two ALBA streets ("Bahnhofstr." and "Bahnhofstraße") that equal each other after normalisation |
| `synthetic_ajaxlist_alt.html` | a search with several results (the prefix search "Alt") |

The tests also build ICS files in memory (all four labels, an unknown label, duplicates,
empty calendars). **Not seen live:** an organic-waste bin ("Biotonne Abholung") and an unknown
label. Their spelling is taken from PLAN.md §3.3.

The dates in the recorded files are those of 2026, so the tests inject the date through
`Options.Now` and never use "today". When ALBA changes its pages and you re-record, the
expected values in `alba_test.go` and `parse_test.go` change too: update them from the new files.
