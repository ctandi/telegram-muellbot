# Test data for the Cederbaum adapter

Recorded from https://www.cederbaum.de/blaue-tonne/ on **2026-12-14** with ONE
request (`curl`, the adapter's User-Agent). Tests never touch the network; they serve
`blaue_tonne.html` from a local test server.

## What `blaue_tonne.html` is

A cut-down copy of the real page (415 KB, 1,820 options) that keeps only the
Abfuhrkalender widget: the two `<script src>` lines, the inline script with
`var rate = [...]`, and the `<form id="waste_calender">` with `<select name="streets">`.
Everything kept is unchanged, except two things:

* **Only whole options were kept** (174 of 1,820): every street that has more than one
  section or a number in its label (all 61 such streets), plus single-section streets
  that matter for matching (umlauts and ß: Äckernkamp, Ägidienmarkt, Am Gaußberg,
  Linnéstr., Hermann-Rautmann-Straße, Koblenzer Straße; the markets Altstadtmarkt,
  Hagenmarkt, Kohlmarkt, Bohlweg; "St."-names; the first and last entries of the list).
* **The `rate` array was rebuilt to match**: the option values are renumbered 0..173 and
  `rate[i]` is the original dates string of the i-th kept option. So each label still
  carries its real dates; only the index differs, which the adapter never stores anyway.

Only PUBLIC places are used in the tests (Altstadtmarkt 7, Adolfstraße, Husarenstraße ...).
No file here is hand-written; the "synthetic" pages that some tests need (an entry
without dates, a re-ordered list, a broken layout) are built inside the test code by
`synthPage`, because they do not exist live.

To re-record: fetch the page once, keep the same kinds of options, renumber, and update
the expected values in `cederbaum_test.go` (they are real dates of 2026-12-14).

## What was found on the live page (2026-12-14)

| Question | Answer |
|---|---|
| Encoding | UTF-8 (`Content-Type: text/html; charset=UTF-8`), umlauts as real characters, no HTML entities in labels |
| Option values | single-quoted integers `'0'`..`'1819'` in page order, one placeholder `value="-1"` ("Wählen Sie Ihre Straße aus"); `rate` has exactly 1,820 strings, `rate[value]` is the entry |
| Unique labels? | No: 6 streets appear twice, the second with a trailing space (Am Hasengarten, Am Westerberge, Henri-Dunant-Str., Im Braumorgen, Lammer Heide, Steinecke); both have identical dates. After trimming the label is unique, so the adapter keeps the first and gives 1,814 keys. Some near-duplicates are distinct options and stay separate: "Peiner Str.101-177" (no space) next to "Peiner Str. 101-177", "Salzdahlumer Str 301-319" (no dot) next to "Salzdahlumer Str. 301-319" |
| Entries without dates | None. Every entry has 4-18 dates. The adapter treats an empty entry as an error in `Fetch` and skips it in `FetchAll` (tested with a built page) |
| Holiday shifts | **Already inside `rate`.** E.g. 156 entries have Thursday 24.12.2026 and 103 have Saturday 02.01.2027 where the weekly rhythm says Friday 25.12./01.01.; the following dates continue the old rhythm (27.11., 24.12., 22.01.). The separate page "Terminverschiebungen" does not need to be read. There is no flag, so `Pickup.Shifted` is derived from the weekday (best effort, see `shiftedDays`); about 690 entries get one or more flags, nearly all in 19.-24.12. and 02.01. |
| Data horizon | `rate` covers 2026-10-01 to 2027-01-29 (88 different days). Every entry ends between 04.01. and 29.01.2027. It includes the past (October, November). Not verified: whether Cederbaum extends the block monthly or replaces it in one go |
| Rhythm | mostly four-weekly (3,877 gaps of 28 days), 1,876 gaps of 14 days (some streets are fortnightly), a few irregular ones |
| robots.txt | HTTP 200 (checked) |

## Label patterns (all distinct shapes, 1,820 labels)

```
Abelnkarre                          no digit: the whole street (about 1,700 labels)
Adolfstr. 31-42                     one range                              (80)
Adolfstr. 1-28 / 43-66              several ranges separated by " / "      (32)
Am Sportplatz 17                    a single number                        (3: also Rebenring 52, Stiddienstr. 100)
Bundesallee 50 / 100-150            single number and range mixed          (1)
Leonhardstr. 1-29 A / 46-63         a letter after a number ("up to 29a")  (1)
Zimmerstr. 1-5 a / 24-27            same, lower case, with a space         (1)
Peiner Str.101-177                  no space before the first number       (1)
Salzdahlumer Str 301-319            abbreviation without dot               (1)
Celler Heerstr. 1-8 / 9-175         ranges that touch or overlap
Cyriaksring 35-61 / 36-61, Hagenring 69-83 / 69-93, Neustadtring 31-48 / 34-48,
Frankfurter Str. 2-49 / 264-282 and / 264-290, Wendenring 1-20 / 25-40 and 1-5 / 10-23
                                    ranges that overlap between sections
Husarenstr.  next to  Husarenstr. 1-16 / 75-80  and  Husarenstr. 17-74
                                    a label WITHOUT numbers next to numbered ones. Its dates
                                    are sometimes the union of the others (Husarenstr.),
                                    sometimes equal to one of them (Bültenweg = 19-76),
                                    so it is never used as "the rest of the street"
```

Nothing like "gerade"/"ungerade" (even/odd) exists today. If it ever appears, the label
is "not understood" (`RangesOK=false`) and `Resolve` hands the sections to the user as
buttons instead of guessing. 61 streets have a number in a label or more than one
section; the fixture keeps all of them.

The adapter ignores the house-number suffix when comparing (12a is inside 1-28); no
label can separate 12 from 12a.
