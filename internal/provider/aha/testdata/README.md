# Test data for the aha adapter

Recorded from https://www.aha-region.de/abholtermine/abfuhrkalender on **2026-12-14**
by `make fixtures` (it runs `cmd/aha-fixtures`, which uses the adapter itself, about
10 requests, one per second). Tests never touch the network; they serve these files
from a local test server.

Only PUBLIC addresses are used:

| Files | Address | Why |
|---|---|---|
| `hannover_*_letter.html` | street lists, letters O and T of Hannover | street matching; `Oderstr.` exists in two districts; `Trammplatz` (Neues Rathaus) is NOT in aha's list |
| `hannover_opernplatz_1_*` | Opernplatz 1, 30159 Hannover (Staatsoper) | normal case: one hidden Ladeort; ICS + table |
| `hannover_opernplatz_99_search.html` | Opernplatz 99 | house number that does not exist: no Ladeort, no table |
| `garbsen_R_letter.html`, `garbsen_rathausplatz_1_*` | Rathausplatz 1, 30823 Garbsen (Rathaus) | Umland: container size in the label ("Restabfall 660/1.100 Liter"), "Papier 2", Weihnachtsbäume, REMONDIS note for Leichtverpackungen |
| `synthetic_multi_ladeort_search.html` | **hand-written** | a house number with several collection points (a `<select name="ladeort">`). Not seen live, see the comment inside the file |

The HTML files are cut down to the calendar part of the page (from
`<div id="kalendertarget">` to `<!-- TYPO3SEARCH_end -->`) to keep them small; the
kept part is unchanged. `*_search.html` is the answer to the first POST (find the
Ladeort), `*_table.html` the answer to the POST that already contains the Ladeort
(they are identical today). `*.ics` is the downloaded calendar.

The dates in the files are those of 2026-12-14, so the tests use fixed dates and
never "today". When aha changes its page and you re-record, the expected values in
`aha_test.go` change too: update them from the new files.
