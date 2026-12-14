# Test data for the srh adapter (Stadtreinigung Hamburg)

Recorded on **2026-12-14** with `curl` (one request about every 2 seconds, 11 requests in
all, User-Agent `Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)`) from
https://www.stadtreinigung.hamburg/abfuhrkalender (address search) and
https://backend.stadtreinigung.hamburg/kalender/abholtermine.ics (calendar). The files hold
the answer bodies unchanged (no headers). Tests never touch the network: they serve these
files from a local test server, and the fake server imitates the search (prefix match, case
does not matter, nothing below 3 characters, at most 10 streets) from the recorded lists.

Only PUBLIC addresses are used, no private one:

| File | Request | Why |
|---|---|---|
| `search_rathausmarkt.json` | search `Rathausmarkt` | main case: Rathausmarkt 5, Hamburg (Rathaus). The Rathaus's own number, 1, is NOT in SRH's list (only 3, 4, 5, 7, 19, `o. Nr.`, `o.Nr.`, `Pavillon 3`), which makes it the "house number missing, show the list" case |
| `search_rathaus_lowercase.json` | search `rathaus` (lower case) | proves case does not matter and returns two streets (Rathausmarkt, Rathausstraße) for the "Nicht dabei" prefix search and the `Str.`/`straße` spelling test |
| `search_moenckebergstr.json` | search `Mönckebergstr` | umlaut works, and the prefix `str` finds `...straße`; limit=10 counts streets (14 house numbers came back) |
| `search_empty.json` | search `Qqqqzzz` | unknown prefix: `[]` with HTTP 200. The same answer came for `Ra` (too short), `Hauptstra` and `Bahnhofstr` (no such street in Hamburg) |
| `rathausmarkt_5.ics` | `?hnIds=227997` | the real calendar of Rathausmarkt 5: 81 events from 2026-12-14 to 2027-04-13, container types black, blue, yellow, christmas |
| `moenckebergstr_1_and_3_batch.ics` | `?hnIds=117368,117271` | the batching check: Mönckebergstraße 1 and 3 in ONE calendar (48 events). Events differ only by `LOCATION`, no hnId inside, so they cannot be split reliably |
| `unknown_hnid.ics` | `?hnIds=999999999` | unknown id: HTTP 200 and a calendar WITHOUT any event, not even a VTIMEZONE |
| `synthetic_streets.json` | **hand-written** | situations that did not occur live: two streets with the same name (`Doppelstraße`), suffix letters (`12a`, `12 b`), a street with one number (`Stichweg`). ids 9xxxxx are invented |
| `synthetic_all_types.ics` | **hand-written** | all container types incl. `green` and `leaf` (not seen live), an unknown type (`bulky`), events without the property, a folded line, a duplicate event and one without a date |

Also seen while recording, but deliberately not stored: `?hnIds=1` is NOT an empty calendar,
it is a real private address. Do not "improve" the unknown-id test with small numbers.

Findings (also in the package comment of `srh.go`):

- Holiday shifts are not marked anywhere in the calendar: `Pickup.Shifted` is always false.
- The ICS endpoint accepts several `hnIds`, but events cannot be assigned back to an hnId
  (only by the `LOCATION` text). So no batching.
- Response headers: `x-ratelimit-limit: 30`, `x-ratelimit-remaining: 29` after each request
  even 2 s apart (short window), ICS `cache-control: max-age=43200`, search `no-store`.

The dates in the files are those of 2026-12-14, so tests use fixed dates and never "today".
When SRH changes its answers and you re-record, update the expected values in `srh_test.go`.
