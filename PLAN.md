# Müllbot: Project Plan

A public Telegram bot that reminds people and groups to take out their trash, based on the official pickup dates for their address.
It runs as a Docker container on TrueNAS, deployed with Portainer.

Status: **planning complete, ready for M0**. Last updated 2026-12-14.

---

## 1. Decisions so far

| Topic | Decision |
|---|---|
| Language | Go (the current stable release), built as one static binary |
| Audience | Public: anyone can use it, in private chats and in groups |
| Pickup data | One adapter per city (provider). The first cities are Hannover (Region), then Braunschweig and Hamburg |
| Bot languages | German and English, chosen per chat |
| Features in v1 | Several reminders per chat, a "done" button with follow-up reminders, duty rotation (groups only), commands |
| First city | **Hannover** (aha). It's the owner's own city, so it gets tested in real use from day one |
| Done button | **One button per message.** One person takes out all bins for a date |
| Rotation | Moves on **every pickup date**, whether or not someone pressed Done |
| Deployment | Portainer stack from the **Web editor** (a pasted copy of `docker-compose.yml`, all values written out, because Portainer doesn't read `.env` files; the token is typed into Portainer only). GitHub Actions builds the image, and the owner clicks "Update the stack" with "Re-pull image" (see §7). *Changed on 2026-12-14 from "stack from the Git repo", see §7.1.* |
| Host | TrueNAS SCALE **24.10.2.4 (Electric Eel)**, native Docker, Portainer as a TrueNAS app |
| Owner | Not a professional programmer. Code must be well commented, and every manual step needs a step-by-step guide (see §10) |
| Bot name | Display name **Tonnen-Ticker**, already registered with BotFather. The username is presumably `@TonnenTickerBot`; confirm it with the owner. The live token is only ever set in Portainer |
| Bot UX | Comfortable and easy: inline keyboards everywhere, one message per flow, almost no typing (§4.1) |
| Reminder times | Users pick **one-hour time windows** ("am Vortag, 15–16 Uhr"), not exact minutes. Each chat gets a fixed slot inside its window, which spreads the sending load evenly (§4.5) |
| Several services per area | An address can have **different services per bin** (operator vs. data source), and for some bins a **choice** (e.g. paper in Braunschweig: ALBA or Cederbaum). Setup starts with the **PLZ**. For each bin with a choice the user picks the service, or "🤷 Weiß nicht", in which case the bot asks all of them (§3.6) |
| Street input | Spelling-tolerant: every entry is checked against a **public street index (OpenStreetMap via OpenPLZ, offline, narrowed by PLZ)** **before** any city website is asked, and the bot offers "Meintest du …?" buttons (§3.9) |
| Fetching from city websites | Pickup dates live in our own DB. New calendar files are fetched **spread over days and weeks**, never all at once (§3.5) |
| Scale | Ready to grow quickly: SQLite, tuned and indexed, is fine far beyond hundreds of users (estimate: 100,000 chats). The real limits are Telegram's sending rate and the city websites, so the design handles those directly (§5, §3.5, §6) |
| Status web interface | LAN only, no login, no HTTPS. Shows users, cities, statistics and health, **totals only** (§8.1) |
| City requests | Users can request unsupported cities from the bot. The requests appear **only in the web interface** (§4.8, §8.1) |
| GitHub repo | `ctandi/telegram-muellbot`, **private** for now. It was still empty on 2026-12-14. The GHCR image will be private too, so Portainer needs credentials (§7.1) |

---

## 2. Tech stack

| Concern | Choice | Why |
|---|---|---|
| Telegram API | [`github.com/go-telegram/bot`](https://github.com/go-telegram/bot) | Maintained, tracks the current Bot API, no dependencies |
| Updates | **Long polling** | TrueNAS needs no open port, reverse proxy or TLS certificate |
| Database | SQLite through `modernc.org/sqlite` (pure Go, no CGO) | One file in a volume, static binary, ZFS snapshots work as backups |
| ICS parsing | Our own small, lenient parser | The provider feeds have quirks (LF line endings, no UID, extra VTIMEZONE) that strict parsers reject |
| HTML scraping | `github.com/PuerkitoBio/goquery` | Needed for Hannover (aha) and the Braunschweig street search |
| Street index | OpenPLZ `streets.csv` (OpenStreetMap, ODbL), filtered to our areas and embedded. Fuzzy matching (Jaro-Winkler, trigrams, Kölner Phonetik) written by us or from a small library | Works offline, no rate limits, typed text never leaves the server (§3.9) |
| i18n | Message catalogs embedded with `embed` (de/en) | Simple, and there are no translation files to manage at runtime |
| Scheduling | Our own loop that runs every minute against the DB | Survives restarts and catches up on missed reminders, no cron library needed |
| Time zones | `time/tzdata` embedded in the binary, default `Europe/Berlin` | Works in a scratch or distroless image |
| Logging | `log/slog` (JSON) | Standard library. A second handler copies warnings and errors into an in-memory ring buffer for the web interface |
| Status web interface | `net/http` + `html/template` + embedded CSS, charts as server-rendered SVG | No JS build, no CDN, no extra dependency |

---

## 3. Providers (city adapters)

### 3.1 Common interface

The address lookup works differently in each city, so it is built as a **step wizard**.
At each step the provider returns either a list of options, shown as a paginated inline keyboard, or a request for free text.
The bot only renders those steps and has no city-specific logic of its own.
A provider is one **data source** (aha, srh, alba_bs, cederbaum_bs). Which providers apply to which area and bin is decided by the coverage registry (§3.6).

```go
type Provider interface {
    ID() string                     // "aha", "srh", "alba_bs", "cederbaum_bs"
    DisplayName(lang string) string
    // Match the street + house number the user confirmed against the street index (§3.9) to this provider's address.
    // Used for every service of a household (§3.6): returns 0 candidates (not found), 1 (resolved) or several (the user must pick).
    Resolve(ctx context.Context, area coverage.Area, a NormalizedAddress) ([]Address, error)
    // Provider-specific follow-up questions after Resolve, e.g. aha's collection point (Ladeort)
    // or a house-number list when the number wasn't found. Returns Done when nothing is left to ask.
    NextStep(ctx context.Context, area coverage.Area, addr Address, answers []Answer) (Step, error)
    // Fallback for "Nicht dabei" (§3.9 step 6): fuzzy search in the provider's own street list.
    SearchStreets(ctx context.Context, area coverage.Area, query string) ([]string, error)
    // Fetch pickups for one resolved address (per-address providers).
    Fetch(ctx context.Context, addr Address) ([]Pickup, error)
}

// Optional: providers whose one request returns the data for every address (Cederbaum).
// The refresh planner then fetches the provider once, as a unit, instead of per address.
type BulkFetcher interface {
    FetchAll(ctx context.Context) (map[string][]Pickup, error) // keyed by address_key
}

type NormalizedAddress struct {
    ZIP, Municipality, Street, HouseNumber, Suffix string // Street as confirmed from the street index (§3.9)
}

type Address struct {
    Provider string
    Params   map[string]string // provider-specific, stored as JSON (e.g. {"hnId":"53814"})
    Label    string            // "Zabelweg 1B, Hamburg"
}

type Pickup struct {
    Date     civil.Date // all-day, local date
    Type     WasteType  // normalized
    RawLabel string     // original provider label (for debugging / unknown types)
}
```

**Normalized waste types:** `residual`, `bio`, `paper`, `packaging` (yellow bin/bag, LVP), `glass`, `christmas_tree`, `leaves`, `other`.
Each type has an emoji and a German and an English name.
An unknown label maps to `other` and keeps its raw label, and it is logged as a warning.
The Home Assistant integration broke more than once on new labels, so unknown labels must never break us.

### 3.2 Hamburg: Stadtreinigung Hamburg (easiest)

- **Address search:** `POST https://www.stadtreinigung.hamburg/abfuhrkalender?tx_srh_pickups[action]=addresses&tx_srh_pickups[controller]=PickUps&type=10002`, as multipart form data with `tx_srh_pickups[street]=<prefix>` and `tx_srh_pickups[limit]=10`.
  - Returns JSON with streets and every house number, each with an `hnId`.
  - It matches by prefix and needs at least 3 characters.
- **Dates:** `GET https://backend.stadtreinigung.hamburg/kalender/abholtermine.ics?hnIds=<hnId>` returns an ICS feed covering about 4 months ahead.
- **Waste type:** read `X-SRH-CONTAINER-TYPE` (`black`/`green`/`blue`/`yellow`/`leaf`/`christmas`). It is machine-readable, so we don't need to parse `SUMMARY`.
- **Resolve:** prefix search with the confirmed street (§3.9) → pick the house number's `hnId` from the returned list. The list is shown only if the number isn't there. We store `hnId`.
- **Gotchas:**
  - The rate limit header says `x-ratelimit-limit: 30` (window unknown).
  - Responses carry `max-age` 12h.
  - An unknown `hnId` returns 200 with an empty calendar.
  - The feed contains a VTIMEZONE for UTC, and dates look like `DTSTART;TZID=Europe/Berlin;VALUE=DATE:`.

### 3.3 Braunschweig: ALBA Braunschweig (medium)

- **Endpoint:** `https://alba-bs.de/service/abfuhrtermine/ajax-kalender.html` with parameters `tx_mfabfallkalender_mfabfallkalender[...]`. No session or cHash is needed.
- **Street search:** `action=ajaxlist&mf-trash-search=<prefix ≥3>`. It returns HTML, and the street links are `a.mf-trash-street`.
- **House numbers:** `action=hnrlist&mf-trash-strasse=<street>` returns links `a.mf-trash-street-nr` that carry `hausnr` and `hausnrzusatz`.
- **Dates:** `action=makeical&controller=Abfallkalender&mf-trash-strasse=…&mf-trash-hausnr=…&mf-trash-hausnrzusatz=…&mf-trash-thisyear=<YYYY>` returns an ICS feed for one full calendar year.
- **Labels:** "Restmüll Abholung", "Biotonne Abholung", "Altpapier Abholung", "LVP Abholung".
- **Resolve:** `ajaxlist` with the confirmed street (§3.9) → `hnrlist` → match the house number and suffix. The list is shown only if they're not there. We store ALBA's street spelling, `hausnr` and `zusatz`. There are no IDs.
- **Gotchas:**
  - The ICS has LF line endings, no UID, and `DTEND == DTSTART`.
  - There is one event per container, so we deduplicate by (date, type).
  - Around the turn of the year we fetch both the current and the next year.
  - `robots.txt` sets `Crawl-delay: 240`. Because there is one yearly ICS per address, the normal `verify` cycle (§3.5) is enough. Background fetches respect the crawl delay (see the per-provider limits in §3.5).
  - The blue paper bin from Cederbaum is **not** included. It's its own provider, and the user chooses between the two (§3.6, §3.7).

### 3.4 Hannover: aha Region Hannover (hardest: scraping)

- **Page:** `https://www.aha-region.de/abholtermine/abfuhrkalender`, a TYPO3 form. There is no JSON API, but also no session or CSRF token.
- **Wizard and flow:**
  1. Municipality: one of 21 from `<select id="gemeinde">`. Usually it **comes from the PLZ** through the coverage registry (`provider_params.gemeinde`), so the user isn't asked again.
  2. Street: the user has already confirmed it against the public street index (§3.9). `Resolve` matches it to aha's spelling using our **cached aha street list for the municipality**.
     - The list is built from `?gemeinde=X&von=<A…Z>`, i.e. the `<select id="strasse">` options (`ID@Label@Ortsteil`). Only the letter page that's needed is fetched (`von=<first letter of the street>`, 1 request), so the user isn't kept waiting. A weekly night job fills all 21 municipalities × 26 letters in the background, rate-limited. Everything is stored in `street_cache`, one entry per municipality and letter.
     - The same cached list is the fallback search for "Nicht dabei" (`SearchStreets`).
  3. House number and suffix come from the user's input (§3.9 step 1).
  4. POST with `anzeigen=Suchen`. The response contains either a hidden `ladeort` or a `<select name="ladeort">`. In the second case the user picks one.
  5. ICS: POST the same fields plus `ladeort` and `ical=…`.
- **Labels:** `Restabfall`, `Bioabfall`, `Papier`, `Leichtverpackungen`, (`Weihnachtsbäume`).
  - In the Umland, `Leichtverpackungen` comes with the note "Die Abfuhr der Gelben Tonne erfolgt 14-täglich durch REMONDIS". These dates are exact and official (§3.8).
- **2027 data:** right now the ICS only holds the rest of 2026, while the 2027 calendar exists only as a PDF (`pdf=Jahreskalender 2027`). Until the ICS for the new year appears, the HTML "next 3 dates" table bridges the gap. Parsing the yearly PDF is an option for later, not v1.
  - A trailing ` *` marks a date moved by a public holiday. We strip it and can show a "shifted" note.
- **Gotchas:**
  - The ICS covers **only the rest of the current year**, and data is released in half-year blocks. To bridge the turn of the year we also scrape the HTML table (`table.table-abfuhr`), which lists the next 3 dates per type.
  - The `ladeort` value has a trailing space. Keep it exactly as it is.
  - The HTML has changed several times (HA issues #1656, #2434, #4115), so this adapter needs fixture tests and active failure monitoring.

### 3.5 Shared provider rules

- **Cache per schedule, not per chat.** All chats whose addresses share a schedule share one `addresses` row and one set of `pickups` (§5.2). For Hannover that's the Ladeort, so a whole street often needs a single fetch.
- **Our own DB is the source of truth.** Reminders, `/next` and the menu read only from `pickups`, never live from a city website.
  - Once fetched, dates stay usable even when a site is down for days.
  - Fetches only top up and check the stored data.

#### Refresh planner: spread fetches over days and weeks

The goal is that no city website ever sees a spike from us, even if hundreds of users from the same city join at once, or all their dates run out at the same time.
Each address has a `next_refresh_at`. It's **always set to a random moment inside a spread window**, never to "now, for everyone".

| Reason (`refresh_reason`) | When | Next fetch |
|---|---|---|
| `new` | An address is added in the wizard | **Immediately**, because the user is waiting. This is the only fetch that skips the spreading |
| `horizon` | The stored dates are about to run out | Spread over the **10 days that end 14 days before `data_until`**. If that's already too late: spread over `clamp(days_left − 4, 1, 10)` days from now |
| `verify` | Routine check that the dates haven't changed (e.g. reworked routes) | Every **28–42 days**, at a random moment |
| `retry` | The last fetch failed | Backoff 1 h → 4 h → 12 h → 24 h, then daily. Each step gets ±20 % jitter |
| `wait` | The provider hasn't published newer dates yet (see "Probe") | **No fetch** (`next_refresh_at = NULL`) until the probe sees new data |

**Example:** 100 Hamburg addresses whose dates all run out in 2 weeks.
- They get random refresh moments spread over the next **10 days**, about 10 fetches a day, instead of 100 at once.
- If only 9 days are left, they're spread over 5 days.

**Probe (publication detection), only for block-publishing providers** (`aha`, `alba_bs`): aha (half-year blocks) and ALBA (one year per file) publish new dates for *all* addresses at once. Asking for every address every day until then would be wasteful and risky. Rolling-window providers (`srh`, about 4 months ahead and updated continuously) don't use the probe or `wait`. They use the normal `horizon` spreading. Bulk providers (`cederbaum_bs`) have their own daily schedule.
- For each provider there's **one probe address**, the one most chats use. Only the probe checks for newer data: every 3–5 days, daily in the last 14 days before the old data ends, and every 6 h in the last 2 days.
- Every other address whose dates run out gets status `wait` and isn't fetched at all.
- As soon as the probe sees dates beyond the old horizon (`provider_state.published_until` moves forward), all waiting addresses of that provider are planned **spread over the next 5–10 days**. Addresses whose data runs out soonest come first.
- For block-publishing providers, a `horizon` fetch is only planned if the provider has actually published beyond what the address already has (`published_until > data_until`). Otherwise the address waits for the probe.

- **Bulk providers** (`BulkFetcher`, e.g. Cederbaum): one request updates *all* their addresses. The planner keeps one schedule for the whole provider (`provider_state.next_refresh_at`): once a day at a random time in the night window. Their `addresses` rows have no refresh times of their own (`next_refresh_at = NULL`, `refresh_reason = 'bulk'`).

**Daily budget and limits per provider:**
- A **rate limiter for background fetches**, configurable per provider. Defaults:

  | Provider | Background limit | Why |
  |---|---|---|
  | `aha` | 1 request / 5 s | no stated limit, so be gentle |
  | `srh` | 1 request / 5 s | header `x-ratelimit-limit: 30` |
  | `alba_bs` | 1 request / 240 s | `robots.txt` `Crawl-delay: 240`. That's about 60 fetches per night window, enough for ~2,000 addresses on a 35-day `verify` cycle |
  | `cederbaum_bs` | 1 request / day (bulk) | one page holds everything |

- **Interactive requests** (the wizard's `Resolve`/`NextStep`/`SearchStreets` while a user is waiting) don't wait for the background limiter. They have their own limiter: at most 1 request/s per provider overall, plus the per-chat limits in §8.3. A user acts like a normal browser visitor, and background work never blocks them.
- A **daily budget**: default 300 fetches per provider per day, configurable. When it's used up, the remaining due fetches move to the next night, ordered by urgency (`data_until` first).
- Routine fetches (`horizon`, `verify`, `wait`/probe) run in the **night window 01:00–05:00**.
  - `new` fetches, and addresses with ≤ 2 days of data left, may run during the day.
  - At night, `new` fetches still go to the front of the queue.
- **Circuit breaker:** if fetches for **3 different** addresses fail in a row, the provider is probably down or blocking us. All routine fetches for it pause for 6 h, and the status page shows red. The stored dates keep working.
- **HTTP caching:** send `If-None-Match`/`If-Modified-Since` where the site supports it, and keep the `ETag`/`Last-Modified` values. Respect `Cache-Control`.
- A clear User-Agent such as `Muellbot/1.0 (+github.com/ctandi/telegram-muellbot)`.
- **Change detection:** if a `verify` fetch returns *different* dates for days that were already known, increase `stats_daily` `schedule_changed`. A later version can tell the affected chats ("Achtung: geänderte Abfuhrtermine").
- **Hamburg batching (to check):** the ICS endpoint accepts several `hnIds` at once. Only batch if each event in the combined ICS can be matched to its `hnId`. Otherwise fetch one by one.
- **Street searches are cached:**
  - aha street lists per municipality: 7 days.
  - Hamburg and Braunschweig prefix searches: 24 h.
- **When a fetch fails:** keep the old data. After 3 failures in a row, notify the admin chat if one is configured (§8.4). If a chat has no known dates for the next 7 days, tell the user.
- **Sanity check:** if a fetch returns 0 events, treat it as suspicious rather than as "no pickups".
- **Tests:** fixtures in `testdata/` (saved HTML, JSON and ICS) for offline tests. Live tests sit behind a build tag (`go test -tags live`) and also run as a nightly CI job, so we notice when a provider changes its site.

### 3.6 Several services per area: the coverage registry

In some places, one household's bins are handled by **different services**, and sometimes there's a **choice** for a bin. Research on 2026-12-14:

| Area | Bin | Who empties it | Where our data comes from | Does the user need to choose? |
|---|---|---|---|---|
| Hannover (city) | all | aha | aha | no |
| Region Hannover (other 20 municipalities) | residual, bio, paper | aha | aha | no |
| Region Hannover (other 20 municipalities) | packaging (yellow bin) | **Remondis** (since 2025, every 14 days) | **aha**: aha's calendar contains Remondis's exact dates. aha calls it "der offizielle Abfuhrkalender" | no. The bot just shows "geleert von Remondis" as information |
| Braunschweig | residual, bio, packaging | ALBA | ALBA | no |
| Braunschweig | **paper** | **ALBA** (paper bin) **or Cederbaum** (blue bin, private, free) | ALBA or Cederbaum | **yes**: a household can have ALBA's bin, Cederbaum's bin, or both. The company sticker on the bin tells which |
| Hamburg | all | Stadtreinigung Hamburg | SRH | no (check for private paper collectors in M5) |

So "who empties the bin" (the **operator**) and "where we get the dates" (the **data source**, i.e. our provider adapter) are two separate things.

**The coverage registry** is the file `internal/coverage/coverage.toml`, embedded and maintained by hand. It describes per **area**:
- the postal codes (PLZ) and the municipality name
- for each bin type, the **options**: operator, data source and a recognition hint

```toml
[[area]]
id    = "region-hannover-garbsen"
name  = "Garbsen"
regional_keys = ["03241005"]                   # official municipality key (example value): source for PLZ + streets (§3.9)
# PLZ list: generated into zips.gen.toml by `make coverage-data`, e.g. 30823, 30826, 30827
provider_params = { gemeinde = "Garbsen" }     # aha wizard skips the municipality step

  [[area.bin]]
  type    = "packaging"
  options = [{ operator = "Remondis", source = "aha" }]   # one option → no question

  [[area.bin]]
  type    = "residual"
  options = [{ operator = "aha", source = "aha" }]
  # … bio, paper the same

[[area]]
id   = "braunschweig"
name = "Braunschweig"
regional_keys = ["03101000"]
# PLZ list: generated into zips.gen.toml

  [[area.bin]]
  type    = "paper"
  options = [
    { operator = "ALBA",      source = "alba_bs",      hint = "Aufkleber „ALBA“ auf der blauen Tonne" },
    { operator = "Cederbaum", source = "cederbaum_bs", hint = "Aufkleber „Cederbaum“ auf der blauen Tonne" },
  ]
```

- **Where the postal codes come from:** they're generated from the same OpenPLZ/OpenStreetMap file as the street index, using the municipality keys (`regional_keys`) of each area. The command is `make coverage-data` (§3.9). It writes them into a **separate generated file**, `internal/coverage/zips.gen.toml` (area ID → PLZ list), and never rewrites the hand-edited `coverage.toml`, so its comments survive. Check the result and commit it. The bot makes **no** postal-code lookups at runtime.
- **One postal code, several municipalities** (e.g. border areas): the wizard asks for the municipality with buttons.
- **A postal code we don't know** goes straight to the city request flow (§4.8), with the postal code already filled in.
- **Tests:**
  - Every `source` in the file must exist as a provider.
  - Every PLZ must be valid.
  - Every area must cover at least the bins residual, paper and packaging.

**Choosing a service, or "🤷 Weiß nicht" (§4.2 step 3):**
- **The choices** for a bin with more than one option: `[ALBA] [Cederbaum] [Beide] [🤷 Weiß nicht]`, with the hint "Schau auf den Aufkleber an der Tonne".
- **"Weiß nicht"** makes the bot ask *all* of that bin's options for the address:
  - Only one service finds the address or returns dates: that one is used, and the bot says so ("Gefunden bei Cederbaum").
  - Several services return dates: the bot shows them side by side (next 2 dates each) and asks once more: `[ALBA] [Cederbaum] [Beide] [Weiß immer noch nicht]`.
  - If the user still doesn't know, the bot keeps **all** of them and marks them as `unsure`. Reminders then name the operator, e.g. "🔵 Papier (Cederbaum)", so the user can check the bin sticker on the day.
  - The menu (🗑️ Tonnen) lets the user settle this later. Until then, the menu shows a small hint "❓ Papier: Entsorger unklar".
- **Same bin, same day, from two subscribed services** (only possible with "Beide" or "unsure"): shown as one line naming both operators. The Done button still counts once.

**Address entered only once:**
- Street and house number are asked **once**, centrally, and checked against the public street index (§3.9).
- **Every** service gets the result as a normalized address (PLZ, municipality, street, house number, suffix) and finds it **on its own** (`Resolve`). For example, Cederbaum's section "Adolfstr. 31-42" is chosen automatically from the house number.
- The bot only asks the user if the match is ambiguous. If a service the user *chose* can't find the address, it shows that service's street list. If a service came from "Weiß nicht", it's silently dropped.

**Storage:** a chat now has one or more **sources**, kept in the table `chat_sources` (§5.3). Each source links a schedule (`address_key`) to the bins it provides for this chat.

### 3.7 Braunschweig: Cederbaum (blue paper bin)
- **Page:** `GET https://www.cederbaum.de/blaue-tonne/` (`/blaue-tonne/abfuhrkalender` redirects there). It's a WordPress page of about 416 KB. There's no API, no session and no bot protection, and robots.txt allows it.
- **Streets:** `<select name="streets">` with about 1,820 options. Some labels contain house-number ranges ("Adolfstr. 31-42", "Adolfstr. 1-28 / 43-66").
- **Dates:** an inline JS array `var rate = ["dd.mm.yyyy,dd.mm.yyyy,…", …]`, where the option value is the index into it. That's about 4 months of data (last, current, next and following month).
- **Store the label, never the index**, because the index shifts when Cederbaum changes the list. `address_key` = `cederbaum_bs:<label>`.
- **This is a bulk provider:** **one** request returns the dates for *all* streets. So the refresh planner fetches Cederbaum **once a day** at a random time in the night window, as one unit, not per address (§3.5, `BulkFetcher`). That's 1 request per day, no matter how many users.
- `Resolve`:
  - Find the street by its normalized name.
  - If there are several sections, parse the ranges ("1-28 / 43-66") and choose by house number.
  - If that's impossible, let the user pick.
- **Gotchas:**
  - Holiday shifts are on a separate page ("Terminverschiebungen"). It's still unknown whether `rate` already contains them, so check this in M5.
  - Only Braunschweig is covered.

### 3.8 Remondis (Region Hannover yellow bin): deliberately no adapter
- Remondis empties the yellow bins outside Hannover city, but **aha's calendar already contains those exact dates**. aha writes "datumsscharf inklusive der Feiertagsregelungen". Remondis's own site only shows the rough pattern ("ungerade Woche mittwochs").
- Remondis's site is behind an Akamai bot challenge. **We don't try to get around bot protection.** We don't need to anyway.
- **Watch out:** the yellow-bin contracts are tendered every 3 years, and the current one probably runs until the end of 2027.
  - Add a **coverage check** to the nightly live tests: for one test address in the Umland, aha's ICS must contain `Leichtverpackungen`. If it doesn't, the status page shows red, and the coverage registry has to be updated.
  - From 1 Jan 2027, yellow-bin days change in some Umland areas (aha notice of 2 Dec 2026). The refresh planner's `verify` fetches and the probe pick this up on their own.

### 3.9 Street input: spelling-tolerant matching against a public street index

People mistype street names, especially non-German speakers ("Muhlenweg" for "Mühlenweg", "Lisster Meile"). Spellings also differ: Musterstr. / Musterstrasse / Musterstraße / Muster-Str.
So the bot **checks every street entry against a public street index first, narrowed down by PLZ**, and asks "Meintest du …?" with buttons. **The city websites only ever receive a confirmed street.**

**Data source: OpenPLZ, OpenStreetMap extract** (checked 2026-12-14)
- File: `https://raw.githubusercontent.com/openpotato/openplzapi.data/main/src/de/osm/streets.csv`. That's about 55 MB covering all of Germany, last updated November 2025.
- Columns: `Name,PostalCode,Locality,RegionalKey,Borough,Suburb`. Example: "Lister Meile", 30161, Hannover, 03241001, Mitte, Oststadt.
- **Licence: ODbL 1.0** (© OpenStreetMap contributors). **Attribution is required**: in `/help`, `/privacy`, the README and the status page footer, e.g. "Straßendaten © OpenStreetMap-Mitwirkende, ODbL, via OpenPLZ".
  - Our filtered extract is a derived database. The repo keeps the extraction script, so anyone can rebuild it from the public source. Check the ODbL obligations before the public launch (M7).
- **Quirks from its README:**
  - "Straße/Strasse" has been shortened to "Str.". Our normalization takes care of that.
  - Each street is assigned to the PLZ **at its geometric centre**. A long street that crosses PLZ borders therefore appears under only one PLZ. Hence the widening step below.
  - It contains some junk (footways with odd names). Ranking and the provider check afterwards make that harmless.
  - There are **no house numbers**. The provider checks those.
- The same API also has an online interface (`/de/Streets?name=…&postalCode=…`). **We don't query it at runtime.** We build our own offline index (below), which means no third-party dependency, no rate limits, and no user input leaves our server.

**The offline index (`internal/streets`):**
- A dev command, `make coverage-data`, downloads `streets.csv` once. It filters it to the official municipality keys (`RegionalKey`) of the areas in `coverage.toml`, e.g.:
  - `03241…` Region Hannover
  - `02000000` Hamburg
  - `03101000` Braunschweig
- It writes the result as `internal/streets/data/streets.csv.gz`, a few hundred KB, which is committed and embedded in the binary.
- **The same run also produces the PLZ lists for `coverage.toml`** (§3.6). One open source covers both.
- Update: rerun the command, for example every 6 months or when new areas are added. A GitHub Actions job can do it monthly and open a pull request.
- At startup the bot loads it into memory as `map[PLZ][]Street` plus a per-municipality list. That's a few tens of thousands of streets, so a few MB of RAM.
  - Entries are deduplicated by (name, PLZ); the CSV has one row per suburb.
  - Each street gets its normalized keys and its phonetic code computed in advance.

**Matching:**
1. **Read the input:** a single message with street **and** house number, e.g. "Musterstrase 20a" or "20a Musterstr." (the number may come first, as in English).
   - A regex splits off the number, suffix and ranges ("20", "20a", "20 a", "20-22").
   - With no number, the bot asks for it after the street is confirmed.
2. **Normalize**, for both the input and the index:
   - lower case, trim
   - "-", "." and spaces removed for comparing
   - ß → ss
   - umlauts in **two variants**: ä → ae *and* ä → a. That way both "Muehlenweg" and "Muhlenweg" find "Mühlenweg"
   - the endings `straße|strasse|str.|str|street|st` (at the end) → `str`
   - `platz/pl.` → `pl`
   - a leading `st.` → `sankt`
3. **Candidates:**
   - First the streets of the entered PLZ.
   - If the best score there is below 0.85, widen to **all PLZ of the municipality**. The PLZ is then shown in the button, e.g. "Lister Meile 20 (30163)".
4. **Score**, from 0 to 1, as the maximum of:
   - Jaro-Winkler on the normalized keys
   - trigram similarity (Jaccard)

   Plus bonuses:
   - +0.10 if the **Kölner Phonetik** codes match. This is a German phonetic algorithm: "Maier", "Meyer" and "Mayr" sound the same.
   - +0.05 for a prefix match

   Thresholds and weights are fixed by the test corpus (below).
5. **Decide:**
   - **Exactly one exact match** after normalization ("musterstrasse" = "Musterstr."): accept it **without asking**. The confirm screen shows it anyway.
   - **Otherwise:** show the top 5 with a score ≥ 0.75 as buttons:
     ```
     🔍 Meintest du:
     [Musterstr. 20]
     [Musestraße 20]
     [Musterweg 20]
     [✏️ Neu eingeben]  [🤷 Nicht dabei]
     ```
     (In English: "Did you mean:".) The button labels show the street the way the index spells it, plus the house number.
   - **Nothing above 0.75:** "Die Straße habe ich in {PLZ} nicht gefunden" with `[✏️ Neu eingeben] [🔢 Andere PLZ] [🤷 Trotzdem suchen]`.
6. **"Nicht dabei" / "Trotzdem suchen":** the street may be missing from OpenStreetMap (a new development area).
   - The bot falls back to the **provider's own street list**, e.g. aha's cached list per municipality (§3.4), or the SRH/ALBA prefix search, and uses the same fuzzy matching on it.
   - Only if that also finds nothing does the address count as "not found". The bot then offers help: check the PLZ, or try a nearby street.
7. **Hand-over to the services:** the confirmed street plus house number becomes the `NormalizedAddress` (§3.1), and **every** service resolves it with `Resolve`.
   - Inside the adapter, the index spelling is matched to the provider's spelling by normalized comparison: "Musterstr." = "Musterstraße" = aha "Musterstr.".
   - Only if the provider has several close candidates, or the house number doesn't exist, does the bot ask again. For Hamburg and ALBA it shows that street's house-number list.

**Tests** (`internal/streets`, table-driven), each with an expected top result:
- spelling variants: "Musterstrasse 20" / "Musterstraße 20" / "musterstr 20" / "Muster-Str. 20"
- typos: "Lisster Meile 12", "Listr Meile 12"
- umlauts without dots: "Muhlenweg 3", "Goethestrasse", "Gothestr."
- the number first: "12 Lister Meile"
- a street in a neighbouring PLZ (the widening case)
- nonsense input: no false hit with a score ≥ 0.75
- a benchmark: one match against the largest PLZ must take < 1 ms

**Status page (§8.1):** counts only, never what was typed:
- how often the matching was exact, how often there were suggestions, and how often "Nicht dabei" was chosen
- how often the provider fallback found the street

A high "Nicht dabei" rate means the index needs updating.

---

## 4. Features and bot UX (v1)

### 4.1 UX principles

Using the bot should feel effortless. These rules apply to every screen:

- **Tap, don't type.** Everything works through inline keyboards. Typing is only needed where it can't be avoided: the PLZ, the street with house number, and a city request.
- **Every command is also a button, and every command has a German name.** Whatever a command does must be reachable by tapping, starting at the home menu (decided by the owner on 2026-12-14). Reminder pause/resume sits in the home menu *and* on the reminders screen. Commands are registered under their English name and a German one (`/menue`, `/naechste`, `/woche`, `/erinnerungen`, `/tonnen`, `/pause`, `/fortsetzen`, `/einstellungen`, `/adresse`, `/hilfe`); the German menu shows the German names, and both sets always work. Telegram only allows `a–z`, digits and `_` in command names, so no umlauts. The names live in the texts as `cmdname_<key>`. `TestEveryCommandIsReachableFromTheMenu` guards the first rule: add every new command to it.
- **One message per flow.** Wizards and menus edit the *same* message (`editMessageText`/`editMessageReplyMarkup`) instead of posting new ones, so the chat stays tidy.
  - **Exception, text steps:** Telegram can't add a `ForceReply` by editing a message. So a text step (PLZ, address, city request) sends a **new** short prompt with `ForceReply`, and stores its `prompt_msg_id` in the session's `state_json`.
  - The answer is matched to the session by `(chat_id, user_id)`; there's at most one active session per user and chat.
  - After the answer, the bot deletes its prompt, and in private chats also the user's answer. In groups the bot is usually not an admin, so it can't delete the user's answer. Then it continues by editing the main wizard message.
- **No dead ends.** Every screen has "« Zurück" and, where it makes sense, "✖️ Abbrechen".
- **Instant feedback.** Every button press is answered with `answerCallbackQuery`, as a short toast like "Gespeichert ✓" or "Nur Admins können das ändern".
- **Good defaults.** Setup takes about 7 taps plus 2 short text entries, and everything can be changed later from the menu.
- **Friendly dates:** "Heute", "Morgen (Di, 15.12.)", "In 3 Tagen (Fr, 18.12.)". A date moved because of a public holiday gets "(verschoben)" after it.
- **Errors say what to do next** and offer a "🔄 Nochmal versuchen" button. Users never see stack traces or raw provider errors.
- **The same emoji for each waste type everywhere:**

  | Type | Emoji | DE | EN |
  |---|---|---|---|
  | residual | ⚫ | Restmüll | General waste |
  | bio | 🟤 | Biotonne | Organic waste |
  | paper | 🔵 | Papier | Paper |
  | packaging | 🟡 | Gelbe Tonne / Gelber Sack | Packaging (yellow bin) |
  | glass | 🟢 | Glas | Glass |
  | christmas_tree | 🎄 | Weihnachtsbaum | Christmas tree |
  | leaves | 🍂 | Laubsäcke | Leaf bags |
  | other | 🗑️ | (provider label) | (provider label) |

**Telegram features we use:**
- Inline keyboards with callback queries, and editing messages in place.
- **The command menu** (`setMyCommands`), set per scope and language (de/en):
  - private chats: the full list
  - groups: `/next`, `/week`, `/join`, `/leave`, `/menu`
  - group administrators: additionally the settings commands
- **`ForceReply` with `selective: true`** for text input. In groups this is *required*: with privacy mode on, the bot only sees commands and replies to its own messages.
- **Deep links:**
  - `https://t.me/TonnenTickerBot?startgroup=setup` behind a "👥 Zu einer Gruppe hinzufügen" button.
  - `?startgroup=copy_<token>` to give a group the same settings as a private chat (§4.3).
- **The bot description and short description** (`setMyDescription`, `setMyShortDescription`, de/en), set in code at startup. They're shown before a user presses Start.
- **Mentions** for the rotation via `tg://user?id=<id>` links (HTML parse mode). These also work for people without a username.

**Implementation rules for the UI:**
- Callback data is limited to 64 bytes. Use a short scheme `<area>:<action>[:<arg>]`, e.g. `m:home`, `rem:del:12`, `wiz:pick:3`, `done:845`.
  - Long values such as street names never go into callback data. The wizard stores the current option list in `wizard_sessions`, and the button carries only the index.
- Wizard sessions expire after 30 minutes. Pressing an expired button shows the toast "Abgelaufen – bitte neu starten" and offers a restart button.
- Every screen is a pure function, `render(state) (text, keyboard)`. That way screens can be tested with golden files and no Telegram connection. A central callback router sends button presses to the right handler.
- In groups, settings buttons check admin status with `getChatMember`, cached for 10 minutes. When a non-admin presses one, they get a toast.

### 4.2 Setup in a private chat (`/start`)

The language is detected from Telegram's `language_code`. The welcome screen offers a one-tap switch.

```
👋 Hallo! Ich bin Tonnen-Ticker. Ich erinnere dich rechtzeitig,
wann welche Tonne an die Straße muss.
[📍 Adresse einrichten]
[🇬🇧 English]
```

1. **PLZ:** "Wie lautet deine Postleitzahl?" (ForceReply, 5 digits).
   - Unknown or not yet supported: "Hier bin ich leider noch nicht unterwegs" with `[🏙️ Stadt wünschen]` (§4.8, PLZ already filled in) and `[🔢 Andere PLZ]`.
   - If the PLZ covers several municipalities: pick one with buttons.
2. **Bins:** "Welche Tonnen hast du?" shows toggles for the bins the coverage registry lists for this area. All are on by default.
3. **Service for each bin with a choice** (only if the area has one, e.g. paper in Braunschweig):
   ```
   🔵 Wer leert deine Papiertonne?
   Tipp: Schau auf den Aufkleber an der Tonne.
   [ALBA]  [Cederbaum]
   [Beide] [🤷 Weiß nicht]
   ```
   - Operators that need no choice are just shown, e.g. "🟡 Gelbe Tonne: geleert von Remondis".
4. **Street and house number** in one message: "Wie lautet deine Adresse? Zum Beispiel: Musterstraße 12a" (ForceReply).
   - It's checked against the public street index for this PLZ (§3.9). Typos and spelling variants are fine.
   - An exact match is accepted directly. Otherwise:
     ```
     🔍 Meintest du:
     [Musterstr. 20]
     [Musestraße 20]
     [✏️ Neu eingeben]  [🤷 Nicht dabei]
     ```
   - If the house number is missing, the bot asks for it after the street is chosen.
5. **Services resolve the address** in the background (§3.6). There's a short "⏳ Ich frage die Termine ab…" message, edited in place. Only the confirmed street is sent to the city websites. The bot asks only if something is ambiguous:
   - Hannover: choose the collection point, if aha offers more than one.
   - Hamburg and Braunschweig: if the house number doesn't exist, choose from that street's list, with numeric pages `[1–20] [21–40] …`.
   - The "Weiß nicht" comparison happens here.
6. **Confirm** (a bin chosen in step 2 with no dates found at this address is pointed out here):
   ```
   📍 Lister Meile 12, 30161 Hannover
   Die nächsten Abholungen:
   Morgen (Di, 15.12.)   ⚫ Restmüll · 🟡 Gelber Sack
   Fr, 18.12.            🔵 Papier
   Stimmt das?
   [✅ Ja, passt]  [✏️ Ändern]
   ```
7. **Reminders**, with presets as toggles (several can be chosen):
   `[✅ 🌆 Vorabend 18–19 Uhr] [⬜ 🏠 Vortag 15–16 Uhr] [⬜ 🌅 Morgens 6–7 Uhr] [⚙️ Anderes Zeitfenster]`, then `[Weiter »]`.
   - The texts always say "zwischen 18 und 19 Uhr", never an exact minute (§4.5).
8. **Done:** a summary, then `[🏠 Menü]` and `[👥 Auch in einer Gruppe nutzen]`.

### 4.3 Groups
- When the bot is added to a group, it posts a greeting with `[⚙️ Einrichten]`.
  - Only admins can run the setup. It's the same wizard, and in groups text input uses selective ForceReply.
- **Copy settings:** after a private setup, `[👥 Auch in einer Gruppe nutzen]` opens a `startgroup=copy_<token>` deep link.
  - In the chosen group, the bot takes over the address, reminders and bin selection in one step, without a second setup.
  - The token is single-use and valid for 1 hour.
- After setup, the bot offers the rotation: `[🙋 Ich bin dabei]`.

### 4.4 Home menu (`/menu`, or `/start` once set up)

```
🗑️ Tonnen-Ticker · Lister Meile 12, Hannover
Nächste Abholung: Morgen (Di, 15.12.) ⚫ Restmüll · 🟡 Gelber Sack

[📅 Termine]        [⏰ Erinnerungen]
[🗑️ Tonnen]         [📍 Adresse]
[👥 Rotation]       [⏸️ Pause]          ← Rotation only in groups
[⚙️ Einstellungen]
```

- **Termine:** the next 14 days by date. A toggle `[Nach Datum] [Nach Tonne]` switches to the next 3 dates per bin.
- **Pause:**
  - Choose `[3 Tage] [1 Woche] [2 Wochen] [Bis auf Weiteres]`.
  - While paused, the menu shows "⏸️ Pausiert bis 28.12." with `[▶️ Fortsetzen]`.
- **Einstellungen (settings):**
  - Language.
  - Follow-up reminders: interval `[30 Min] [1 Std] [2 Std] [Aus]`, until `[21:00] [22:00] [23:00]`.
  - "Nach Erledigt keine weiteren Erinnerungen" (no more reminders after Done), as a toggle.
  - Privacy information.
  - Delete data, with a confirmation step: `[🗑️ Ja, alles löschen] [Abbrechen]`.

### 4.5 Reminders
- **Several reminders per chat** (at most 5). Each has a day offset (`-1` = the day before, `0` = the day itself) and a **one-hour time window**, e.g. 15–16 Uhr.
  - Optionally a reminder can be limited to certain bins.
- **Why windows instead of exact times:**
  - Most people would choose round times like 18:00 or 19:00, so every reminder would go out in the same minute.
  - With windows, the bot spreads the messages over the whole hour. 10,000 chats in the same window is only about 3 messages/s, far below Telegram's limit of about 30/s.
  - It's also kinder to the users: nobody needs a reminder at an exact minute.
- **The slot inside the window is fixed for each chat:**
  - `send_min = window_start + (hash(chat_id, day_offset, window_start) mod 60)`, using FNV-1a. It's calculated when the reminder is saved.
  - So a chat always gets its reminder at the same moment, e.g. always around 15:23, which is consistent from week to week. The load is spread evenly over the hour.
  - The sender adds 0–59 s of random jitter, so there are no spikes at full minutes.
  - The bot never shows the exact slot. Texts always say "zwischen 15 und 16 Uhr".
- **Reminder screen:**
  ```
  ⏰ Deine Erinnerungen
  1. Am Vortag, 15–16 Uhr · alle Tonnen
  2. Am Abholtag, 6–7 Uhr · nur ⚫ 🟡
  [➕ Neue Erinnerung]
  [✏️ 1] [🗑️ 1]   [✏️ 2] [🗑️ 2]
  [« Zurück]
  ```
- **Adding a reminder, with no typing:**
  1. `[Am Vortag] [Am Abholtag]`
  2. Window grid, 3 per row: `[5–6] [6–7] [7–8] … [21–22] [22–23]` (labelled "Uhr")
     - Pickup-day windows end at 9 Uhr.
     - Below the grid on the pickup-day screen: "Die Abfuhr beginnt oft schon ab 6 Uhr – der Vorabend ist sicherer."
  3. Bins: `[Alle]` or toggles
  4. Saved, followed by a toast like "Gespeichert ✓ Am Vortag zwischen 15 und 16 Uhr".
- **There is one message per reminder**, listing every bin due that day.
- **Catch-up:**
  - The scheduler stores the last minute it processed (`meta.scheduler_cursor`, §5.3).
  - After a restart it processes everything from the cursor up to now, at most 24 h back, for **both** day offsets. So a `day_offset = -1` reminder from yesterday evening is still found after midnight.
  - A reminder that's late is still sent until **09:00 on the pickup day**, and dropped after that.
  - Late reminders count as "outside window" on the status page.
- **No duplicates:** a `reminder_log` row `(reminder, pickup_day)` is written before sending (§5.3).

### 4.6 The reminder message: Done, snooze and follow-ups

```
🗑️ Morgen ist Abholung (Di, 15.12.):
⚫ Restmüll
🟡 Gelber Sack (verschoben)
👤 Dran ist: Anna                     ← groups with rotation only
[✅ Rausgestellt]  [⏰ In 1 Std. nochmal]
```

- **✅ Rausgestellt (one button for all bins):**
  - The message is edited to "✅ Erledigt von Anna um 19:42" and the buttons are removed.
  - Follow-ups stop. Later reminders for the same date are skipped (a setting).
- **⏰ Snooze:** shows the toast "Okay, ich melde mich um 20:42". A new reminder comes exactly 1 hour later, and the next regular follow-up moves accordingly.
- **Follow-ups:**
  - If nobody presses Done, the bot sends a follow-up every X minutes until the cut-off time.
  - Only the *newest* reminder message has active buttons. The buttons on older ones are removed, so there aren't five open Done buttons in the chat.
  - Follow-ups only apply to reminders sent the day before.

### 4.7 Duty rotation (groups only)

```
👥 Rotation
1. Anna   ← dran am Di, 15.12.
2. Ben
3. Carla
[🙋 Ich bin dabei]  [🚪 Ich steige aus]
[🔀 Reihenfolge ändern]  [⏭️ Weiterschieben]      ← admins only
```

- The person on duty is set when the first reminder for a pickup date goes out. That person takes out **all** bins due that day.
- The rotation moves to the next person **on every pickup date**, whether or not someone pressed Done. Anyone can press Done, and the message shows who did it.
- **Reorder:** tap a name, then `[⬆️] [⬇️]`.
- Planned for later: swapping with another person.

### 4.8 Requesting a city
- It starts when the PLZ entered in setup isn't covered (§4.2 step 1). `[🏙️ Stadt wünschen]` is also in `/help`. Started from there, the bot asks for the PLZ first; it's optional, with `[Überspringen]`.
- **Flow:**
  1. The PLZ is already known from setup, or was just asked for.
  2. "Welche Stadt oder Gemeinde?" (ForceReply)
  3. The bot replies: "Danke! Ich habe deinen Wunsch notiert. 4 Leute wünschen sich bereits Musterstadt." with `[🔢 Andere PLZ] [« Zurück]`
  - The bot **promises nothing**: no date, no notification.
- **Storage:** `city_requests` stores the normalized city name, the display name, the optional postal code and the chat ID. The chat ID is only for deduplication: one request per chat and city.
  - Limit: at most 3 requests per chat per day.
- **Requests appear only in the web interface** (§8.1). The bot doesn't send them to Telegram.
- Planned for later (optional): a `[🔔 Benachrichtige mich]` button that, with consent, messages the user once their city is supported.

### 4.9 Commands

Commands are shortcuts. Everything can also be reached through `/menu`.

| Command | Purpose | Where |
|---|---|---|
| `/start` | Setup, or the menu once set up | everywhere |
| `/menu` | Home menu | everywhere |
| `/next` | The next pickups | everywhere |
| `/week` | Pickups for the next 7 days | everywhere |
| `/reminders` | Manage reminders | private chats, group admins |
| `/bins` | Choose which bins to be reminded of | private chats, group admins |
| `/address` | Change the address | private chats, group admins |
| `/settings` | Settings | private chats, group admins |
| `/pause` / `/resume` | Pause reminders / resume them | private chats, group admins |
| `/join` `/leave` `/rotation` | Duty rotation | groups |
| `/privacy` | Which data is stored | everywhere |
| `/delete` | Delete all data (asks for confirmation) | private chats, group admins |
| `/help` | Help | everywhere |

## 5. Data model and efficiency (SQLite)

The bot should cope well if it becomes popular quickly. This section explains why SQLite is enough, and how the schema and the code stay fast.

### 5.1 Capacity estimate

Assumptions per chat: about 2 reminders, 2–3 pickup days per week, and about 100 pickup dates per address per year.

| | 1,000 chats | 10,000 chats | 100,000 chats |
|---|---|---|---|
| DB size (1 year) | ~10 MB | ~100 MB | ~1 GB |
| Scheduler query per minute (indexed) | < 1 ms | a few ms | ~10–20 ms |
| DB writes on a busy evening | < 1 per second | a few per second | ~30/s |
| **Telegram:** *all* chats choose the same one-hour window (worst case), with slots spread over the hour (§4.5) | **~0.3 msg/s** | **~3 msg/s** | ~28 msg/s ⚠️ (above our 25 msg/s cap) |
| City website fetches per day, all providers, spread with the refresh planner (§3.5): `verify` every ~35 days plus `horizon` | ~30 | ~300 (≈ 1 every 50 s in the night window) | ~3,000, so raise the budget or lengthen the `verify` interval |

**Conclusions:**
- **SQLite comfortably handles 100,000 chats.** It runs in the same process, has no network round trip, and WAL mode lets reads and writes happen at the same time.
  - Hundreds or thousands of users are far below what it can do.
  - A separate database server such as Postgres would only add work (another container, backups, a password) and wouldn't make the bot faster.
- **The real limits are Telegram's sending rate and how much load the city websites can take.** The design addresses both with the priority send queue (§6) and the refresh rules (§3.5).
  - **Time windows** remove Telegram's rate limit as a practical problem: the load is spread over the hour instead of landing in one minute. The queue sends at most ~25 msg/s, so up to ~90,000 reminders fit into one window. Only beyond that, in the extreme case that everyone picks the same window, would reminders spill past the window end.
  - **The refresh planner** spreads fetches over days and weeks, with a daily budget per provider, so the city websites never see a spike.
  - Last resort, only if that ever happens: Telegram's paid broadcasts (`allow_paid_broadcast`, up to 1000 msg/s, 0.1 Stars per message above the free 30/s), behind a config switch.
- **It runs as exactly one instance.** Long polling allows only one consumer of `getUpdates` per bot, so the bot can't run several copies side by side, and it doesn't need to.
  - If it ever outgrows one instance (far beyond 100,000 chats), the path is webhooks plus Postgres.
  - So that this stays a contained change, **all SQL lives in `internal/store`**. No other package writes SQL.

### 5.2 Schema design rules
- **`STRICT` tables:** SQLite checks column types like a "real" database does.
- **`WITHOUT ROWID`** for tables with a composite primary key (`pickups`, `pickup_notices`, …). The rows are stored directly in key order, which takes less space and makes lookups faster.
- **Timestamps are `INTEGER` Unix seconds**, which are compact and fast to compare. Calendar days are `TEXT` `'YYYY-MM-DD'`, which sorts correctly and stays readable.
  - A time of day is stored as minutes since midnight. 15:00 = 900, so the reminder window 15–16 Uhr is `window_start_min = 900`, and its fixed slot is e.g. `send_min = 923`.
- **Waste types are bits in an integer** (`type_bit`), so filters are a single `&` operation in SQL instead of extra join tables:

  | Type | Bit |
  |---|---|
  | residual | 1 |
  | bio | 2 |
  | paper | 4 |
  | packaging | 8 |
  | glass | 16 |
  | christmas_tree | 32 |
  | leaves | 64 |
  | other | 128 |

  - `chats.types_mask = 255` means all bins.
  - `reminders.types_mask = 0` means all bins the chat has enabled.
- **Addresses are deduplicated by their schedule**, not by the house number:
  - `address_key` is `"<provider>:<schedule id>"`, e.g. `aha:Hannover:01946-0010` (Gemeinde + Ladeort), `srh:53814` (hnId), `alba_bs:Hauptstraße|1|C`, `cederbaum_bs:Adolfstr. 31-42`. The prefix is always the provider ID.
  - Many households on the same street share one entry, which means one fetch and one set of `pickups` rows.
  - The user's own address text is stored per chat (`chats.address_label`).
- Partial indexes (`WHERE …`) cover only the rows the hot queries actually look at.
- Foreign keys to `chats` use `ON DELETE CASCADE`, so `/delete` removes all of a chat's data with **one** `DELETE FROM chats`. `chat_sources.address_key` deliberately has no ON DELETE action, so an address that's still in use can't be deleted. `provider_state.probe_address_key` uses `SET NULL`.

### 5.3 Schema (`migrations/0001_init.sql`)

```sql
CREATE TABLE addresses (
  address_key     TEXT PRIMARY KEY,           -- "<provider>:<schedule id>", see §5.2
  provider        TEXT NOT NULL,              -- aha | srh | alba_bs | cederbaum_bs
  params_json     TEXT NOT NULL,              -- what the provider needs to fetch
  city            TEXT NOT NULL,              -- town for statistics, e.g. "Garbsen"
  data_until      TEXT,                       -- last known pickup day
  last_fetch_ok_at INTEGER,                   -- time of the last successful fetch
  last_fetch_err  TEXT,
  fail_count      INTEGER NOT NULL DEFAULT 0,
  next_refresh_at INTEGER,                    -- NULL = no own schedule: 'wait' (probe) or 'bulk' (§3.5)
  refresh_reason  TEXT NOT NULL DEFAULT 'new'
                  CHECK (refresh_reason IN ('new','horizon','verify','retry','wait','bulk')),
  etag            TEXT,                       -- HTTP caching
  last_modified   TEXT,
  last_changed_at INTEGER,                    -- last time a verify fetch found changed dates
  unused_since    INTEGER                     -- set when the last chat_sources row goes away; NULL = in use
) STRICT, WITHOUT ROWID;
-- New rows are inserted with next_refresh_at = now (reason 'new'), or NULL + 'bulk' for bulk providers.
-- Who *empties* a bin (e.g. Remondis) is not stored here: it comes from coverage.toml via (chats.area_id, bin, provider).
CREATE INDEX addresses_refresh ON addresses(provider, next_refresh_at) WHERE next_refresh_at IS NOT NULL;
CREATE INDEX addresses_waiting ON addresses(provider, data_until) WHERE next_refresh_at IS NULL AND refresh_reason = 'wait';

-- One row per provider: publication detection and circuit breaker (§3.5)
CREATE TABLE provider_state (
  provider          TEXT PRIMARY KEY,
  probe_address_key TEXT REFERENCES addresses(address_key) ON DELETE SET NULL,
  published_until   TEXT,                     -- furthest pickup day seen in any fetch
  last_probe_at     INTEGER,
  paused_until      INTEGER,                  -- circuit breaker
  consecutive_fails INTEGER NOT NULL DEFAULT 0,
  next_refresh_at   INTEGER                   -- bulk providers only (§3.7): one fetch for all addresses
) STRICT, WITHOUT ROWID;

CREATE TABLE chats (
  chat_id         INTEGER PRIMARY KEY,        -- Telegram chat ID (rowid alias = fastest lookup)
  type            TEXT    NOT NULL,           -- private | group | supergroup
  lang            TEXT    NOT NULL DEFAULT 'de',
  tz              TEXT    NOT NULL DEFAULT 'Europe/Berlin',
  zip             TEXT,                       -- PLZ from setup
  area_id         TEXT,                       -- coverage registry area, e.g. "braunschweig"
  address_label   TEXT,                       -- "Lister Meile 12, Hannover" (shown only to this chat)
  types_mask      INTEGER NOT NULL DEFAULT 255,
  paused_until    INTEGER,                    -- NULL = active; very large value = paused indefinitely
  nag_interval_min INTEGER NOT NULL DEFAULT 60,   -- 0 = no follow-ups
  nag_until_min   INTEGER NOT NULL DEFAULT 1320,  -- 22:00
  skip_after_done INTEGER NOT NULL DEFAULT 1,
  rotation_next   INTEGER NOT NULL DEFAULT 0,     -- position of the next person on duty
  setup_done      INTEGER NOT NULL DEFAULT 0,
  active          INTEGER NOT NULL DEFAULT 1,     -- 0 after 403 (blocked / removed)
  created_at      INTEGER NOT NULL,
  deactivated_at  INTEGER
) STRICT;

-- Which schedules a chat follows, and which bins each one provides for it (§3.6).
-- Usually 1 row per chat; more if bins come from different services (e.g. ALBA + Cederbaum).
CREATE TABLE chat_sources (
  chat_id     INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  address_key TEXT    NOT NULL REFERENCES addresses(address_key),
  types_mask  INTEGER NOT NULL,               -- bins taken from this schedule
  unsure      INTEGER NOT NULL DEFAULT 0,     -- 1 = "Weiß nicht": name the operator in reminders
  PRIMARY KEY (chat_id, address_key)
) STRICT, WITHOUT ROWID;
CREATE INDEX chat_sources_address ON chat_sources(address_key);   -- refresh stats, cleanup of unused addresses

CREATE TABLE pickups (
  address_key TEXT    NOT NULL REFERENCES addresses(address_key) ON DELETE CASCADE,
  day         TEXT    NOT NULL,               -- 'YYYY-MM-DD'
  type_bit    INTEGER NOT NULL,
  raw_label   TEXT    NOT NULL,
  shifted     INTEGER NOT NULL DEFAULT 0,     -- moved because of a public holiday
  PRIMARY KEY (address_key, day, type_bit)
) STRICT, WITHOUT ROWID;
CREATE INDEX pickups_day ON pickups(day);    -- scheduler: "who has a pickup on day X" + pruning

CREATE TABLE reminders (
  id          INTEGER PRIMARY KEY,
  chat_id     INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  day_offset  INTEGER NOT NULL CHECK (day_offset IN (-1, 0)),
  window_start_min INTEGER NOT NULL           -- start of the 1-hour window, e.g. 900 = 15–16 Uhr
              CHECK (window_start_min % 60 = 0 AND window_start_min BETWEEN 0 AND 1380),
  send_min    INTEGER NOT NULL                -- fixed slot inside the window (§4.5)
              CHECK (send_min >= window_start_min AND send_min < window_start_min + 60),
  types_mask  INTEGER NOT NULL DEFAULT 0,
  enabled     INTEGER NOT NULL DEFAULT 1
) STRICT;
CREATE INDEX reminders_due  ON reminders(send_min) WHERE enabled = 1;
CREATE INDEX reminders_chat ON reminders(chat_id);

-- Which reminder has already fired for which pickup day (prevents duplicates after restarts)
CREATE TABLE reminder_log (
  reminder_id INTEGER NOT NULL REFERENCES reminders(id) ON DELETE CASCADE,
  pickup_day  TEXT    NOT NULL,
  sent_at     INTEGER NOT NULL,
  PRIMARY KEY (reminder_id, pickup_day)
) STRICT, WITHOUT ROWID;

-- One row per chat and pickup day, created with the first reminder: Done, follow-ups, snooze, duty
CREATE TABLE pickup_notices (
  chat_id       INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  pickup_day    TEXT    NOT NULL,
  active_msg_id INTEGER,                      -- the one message whose buttons are live
  duty_user_id  INTEGER,                      -- rotation: who is on duty
  done_by_user  INTEGER,
  done_by_name  TEXT,
  done_at       INTEGER,
  next_nag_at   INTEGER,                      -- NULL = no follow-up/snooze pending
  nag_count     INTEGER NOT NULL DEFAULT 0,
  snooze_count  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (chat_id, pickup_day)
) STRICT, WITHOUT ROWID;
CREATE INDEX notices_nag ON pickup_notices(next_nag_at) WHERE next_nag_at IS NOT NULL;

CREATE TABLE rotation_members (
  chat_id      INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  user_id      INTEGER NOT NULL,
  display_name TEXT    NOT NULL,
  position     INTEGER NOT NULL,
  PRIMARY KEY (chat_id, user_id)
) STRICT, WITHOUT ROWID;

CREATE TABLE wizard_sessions (
  chat_id    INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  message_id INTEGER NOT NULL,
  user_id    INTEGER NOT NULL,
  flow       TEXT    NOT NULL,
  step       TEXT    NOT NULL,
  state_json TEXT    NOT NULL,                -- current option list etc., keeps callback data < 64 bytes
  expires_at INTEGER NOT NULL,
  PRIMARY KEY (chat_id, message_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX wizard_expiry ON wizard_sessions(expires_at);
CREATE UNIQUE INDEX wizard_user ON wizard_sessions(chat_id, user_id);   -- one active session per user and chat; text answers are matched here

-- Small key/value store for internal state, e.g. scheduler_cursor (last processed minute, Unix s), last_backup_at
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE copy_tokens (
  token          TEXT    PRIMARY KEY,
  source_chat_id INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  expires_at     INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE street_cache (
  provider   TEXT    NOT NULL,
  scope      TEXT    NOT NULL,                -- e.g. Gemeinde name, or "prefix:lister"
  data_json  TEXT    NOT NULL,
  fetched_at INTEGER NOT NULL,
  PRIMARY KEY (provider, scope)
) STRICT, WITHOUT ROWID;

CREATE TABLE city_requests (
  id           INTEGER PRIMARY KEY,
  city_norm    TEXT    NOT NULL,              -- lower case, umlauts folded: for grouping
  city_display TEXT    NOT NULL,
  postal_code  TEXT,
  chat_id      INTEGER NOT NULL REFERENCES chats(chat_id) ON DELETE CASCADE,
  created_at   INTEGER NOT NULL,
  UNIQUE (chat_id, city_norm)
) STRICT;
CREATE INDEX city_requests_city ON city_requests(city_norm);

CREATE TABLE city_request_status (
  city_norm  TEXT PRIMARY KEY,
  status     TEXT NOT NULL CHECK (status IN ('open','planned','done','declined')),
  updated_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE stats_daily (
  day   TEXT    NOT NULL,
  key   TEXT    NOT NULL,                     -- e.g. reminders_sent, followups, snoozes, tg_429, tg_403
  count INTEGER NOT NULL,
  PRIMARY KEY (day, key)
) STRICT, WITHOUT ROWID;
```

Compared with the first draft: `chat_types`, `rotation_state`, `duty_assignments` and `sent_reminders` are gone. Their jobs are now done by `types_mask`, `chats.rotation_next`, `pickup_notices` and `reminder_log`, which means fewer tables and fewer joins.

### 5.4 SQLite settings and connection handling
- **Two connection pools on the same file:**
  - **Writer:** `SetMaxOpenConns(1)`. DSN with `_txlock=immediate`, so every write transaction takes the write lock at the start. This avoids "database is locked" errors when a read transaction later turns into a write.
  - **Readers:** `SetMaxOpenConns(4)`, opened read-only (`mode=ro` and/or `PRAGMA query_only=1`). They're used for the menu, `/next`, the scheduler queries and the status page.
- **Pragmas** are set through the DSN, so every pooled connection gets them:
  - `journal_mode(WAL)`
  - `synchronous(NORMAL)` (safe in WAL mode)
  - `foreign_keys(1)`
  - `busy_timeout(5000)`
  - `temp_store(MEMORY)`
  - `cache_size(-20000)` (≈ 20 MB)
- Verify the exact DSN syntax (`_pragma=…`, `_txlock=…`, `mode=ro`) in the `modernc.org/sqlite` source before using it.
- Run `PRAGMA optimize` at startup and then once a day.
- **Keep transactions short:**
  - **Never** hold a transaction while calling Telegram or a provider.
  - Pattern: read → network call → short write transaction.
- **Batch writes:** a provider refresh replaces an address's future `pickups` in **one** transaction (delete the future rows, insert the new ones). The scheduler writes `reminder_log` rows in batches.
- Use prepared statements for the hot queries (scheduler, follow-ups, chat lookup).

### 5.5 Hot queries (must stay index-only)
- **Due reminders** (every minute; the window covers catch-up):
  - Start from `reminders_due` (`send_min` between `meta.scheduler_cursor` and now; spans over midnight are split into two ranges).
  - Join `chats` (active, set up, not paused).
  - Join `chat_sources` (primary-key prefix `chat_id`), then `pickups` on `cs.address_key` with `day = today − day_offset` (primary-key lookup).
  - Filter with `(p.type_bit & cs.types_mask & c.types_mask) != 0` and the reminder's mask.
  - Merge identical (day, bin) lines coming from two sources into one line naming both operators.
  - Use `NOT EXISTS` on `reminder_log` (primary-key lookup).
  - Group by reminder, so there's one message per reminder.
- **Follow-ups and snoozes:** `pickup_notices WHERE next_nag_at <= now`, using the partial index, so it only touches pending rows.
- **Refresh:** per provider, `addresses WHERE provider = ? AND next_refresh_at <= now ORDER BY next_refresh_at LIMIT <remaining budget>`.
- **Release after a probe:** `addresses WHERE provider = ? AND next_refresh_at IS NULL ORDER BY data_until` (index `addresses_waiting`). The new spread times are written in one transaction.
- **Status page:** aggregates (`COUNT … GROUP BY`) over `chats` and `addresses` with a 60 s in-memory cache. Each page view costs at most one round of queries per minute.
- Check every hot query with `EXPLAIN QUERY PLAN` in a test. The test fails if a hot query does a full table scan (`SCAN` instead of `SEARCH`).

### 5.6 Housekeeping and backups (nightly job, ~03:30)
- Delete `pickups` older than 30 days.
- Delete `reminder_log` and `pickup_notices` older than 180 days. Their per-day totals are already in `stats_daily`, so the charts stay complete.
- Delete expired `wizard_sessions` and `copy_tokens`. These are also checked hourly.
- Delete `addresses` that have **no** `chat_sources` row at all and have `unused_since` older than 30 days. `unused_since` is set when the last `chat_sources` row for an address goes away (deleted chat, changed address), and cleared if one is added again.
- Delete chats that have been inactive (`active = 0`) for more than 180 days, including all their data.
- **Backup:** `VACUUM INTO '/data/backups/muellbot-YYYY-MM-DD.db'`, keeping the last 7. That's a clean, consistent copy while the bot runs, in addition to ZFS snapshots.
- `PRAGMA optimize`. Also check the WAL file size, which the status page shows.

### 5.7 Performance tests
- A dev subcommand `muellbot seed --chats 10000` fills a test DB with realistic fake data: addresses spread over Hannover and Hamburg, 1–3 reminders each, mixed times.
- Go benchmarks with that data:

  | Query | Must take |
  |---|---|
  | Due-reminders query | < 20 ms |
  | Follow-up query | < 5 ms |
  | All status-page queries together | < 200 ms |

- The `EXPLAIN QUERY PLAN` tests from §5.5.
- **Spreading tests** with a fake clock, so no real waiting:
  - **Refresh planner:** 100 Hamburg addresses whose data ends in 14 days. Their fetches must be spread over ≥ 5 days, with no day above 25 % of them, and all done ≥ 3 days before the data runs out.
  - **Probe:** 500 waiting aha addresses must cause **0** fetches until the probe sees new data, and must then be spread over 5–10 days.
  - **Time windows:** 10,000 reminders in the same window must give no minute with more than 3 % of them.
- Runs in CI. A slow query should fail the build, not surprise us in production.

---

## 6. Architecture and repo layout

```
cmd/muellbot/main.go          config, wiring, graceful shutdown
internal/config/              env parsing
internal/bot/                 callback router, handlers, admin checks
internal/bot/screens/         one file per screen: pure render(state) → (text, keyboard), golden tests
internal/bot/wizard/          setup wizard state machine (sessions in wizard_sessions)
internal/web/                 status web interface: handlers, templates/, static/ (embedded)
internal/health/              in-memory live health (last poll, last tick, queue length) + log ring buffer
internal/stats/               SQL queries for the dashboard, stats_daily counters
internal/scheduler/           minute loop: due reminders, follow-ups, catch-up
internal/refresher/           background provider fetches + rate limiting
internal/coverage/            coverage.toml (areas, PLZ, regional keys, bins → operator/source options) + loader + validation tests
internal/streets/             embedded street index (data/streets.csv.gz), normalization, fuzzy matching, Kölner Phonetik
tools/coveragedata/           dev tool behind `make coverage-data`: downloads OpenPLZ streets.csv, writes PLZ lists + street index
internal/provider/            interface, registry, WasteType
internal/provider/aha/            Region Hannover (aha)
internal/provider/srh/            Hamburg (Stadtreinigung)
internal/provider/albabs/         Braunschweig (ALBA)
internal/provider/cederbaum/      Braunschweig blue paper bin (bulk provider)
internal/ics/                 lenient ICS parser
internal/store/               SQLite repo + migrations/ (internal/store/migrations/*.sql, embedded)
internal/i18n/                de.toml, en.toml (embedded)
internal/sender/              outbound queue with Telegram rate limiting
Dockerfile
docker-compose.yml            Portainer stack
.github/workflows/            test, lint, build+push image, nightly live provider tests
```

**Telegram limits and the send queue** (`internal/sender`):
- Every outgoing message goes through one queue.
  - Overall rate: ~25 messages/s, safely below Telegram's ~30/s.
  - Per chat: at most 1 message/s, and at most 20/min per group.
- **Two priorities:**
  - **Interactive** (button presses, menus, wizard steps) always goes first, so the bot stays responsive even in a busy reminder window.
  - **Bulk** (reminders, follow-ups) fills what's left.
- Several worker goroutines send in parallel, sharing one token-bucket limiter.
- **On 403** (the user blocked the bot, or it was removed from the group): the chat is marked `active=0`.
- **On 429:** the whole queue pauses for `retry_after`.
- **Measurements for the status page:**
  - the age of the oldest waiting message
  - today's p95 delay (actual send time minus the planned slot)
  - how many reminders went out **outside their window**. The target is 0
  - the highest message rate per minute today
- `ALLOW_PAID_BROADCAST` (default off): a last-resort switch that sets `allow_paid_broadcast` on bulk messages (§5.1).

**Handling incoming updates:** updates are processed concurrently. Updates for the *same* chat are handled one after another, using striped mutexes keyed by chat ID, so two quick button taps can't corrupt a wizard session.

---

## 7. Deployment (TrueNAS + Portainer)

### 7.1 Why the image isn't built in Portainer

Portainer can build an image from a `build:` directive in a Git stack.
But users report that on an update it keeps reusing the old, cached image instead of rebuilding ([portainer discussion #11230](https://github.com/orgs/portainer/discussions/11230)). The workaround is to delete the image by hand each time.
That works against our goal that updates are easy, so the build runs elsewhere:

```
git push ──▶ GitHub Actions: test + build image ──▶ ghcr.io/ctandi/telegram-muellbot:latest
                                                         │
Portainer stack (Web editor, owner clicks "Update the stack" + "Re-pull image") ◀──┘
```

- **Change of 2026-12-14:** the stack is **no longer read from the Git repo**. Portainer doesn't read `.env` files, so all values must be written into the compose file, including the bot token. A secret can't live in a file that is read from Git, so the owner pastes `docker-compose.yml` into Portainer's **Web editor** and types the token there. The repo copy keeps a placeholder.
  - Cost: no GitOps polling, so an update is one manual click (Stacks → muellbot → Editor → "Re-pull image" → "Update the stack"). If `docker-compose.yml` changes, the owner has to copy the new lines over by hand. **Whenever a milestone changes the compose file, say so in the hand-over and update `docs/03-portainer-stack.md`.**
  - A possible later improvement that would bring back Git stacks: read the token from a file on the dataset (`TELEGRAM_TOKEN_FILE`). Not built; propose it if the manual update becomes annoying.
- **Update flow:** push to `main`. Actions runs the tests and builds the image. If the tests fail, no image is published, so a broken build never reaches the NAS.
- **Access to the private image:** Portainer needs one read-only GitHub token: a *classic* personal access token with only the **`read:packages`** scope, because GHCR doesn't support fine-grained tokens. Add it in Portainer under Registries as a custom registry `ghcr.io` (username `ctandi`).
  - The guide `docs/03-portainer-stack.md` walks through it click by click, including when it expires and how to renew it.
  - If the image is made public later, this step goes away.

### 7.2 Image
- **Dockerfile:** multi-stage. `golang:<ver>-alpine` builds with `CGO_ENABLED=0`, and the result runs on `gcr.io/distroless/static-debian13`, at roughly 15–20 MB.
  - CA certificates come from distroless, and tzdata is embedded.
  - A healthcheck runs `muellbot healthcheck`, a subcommand that calls `http://127.0.0.1:8080/healthz` (§8.1). Distroless has no curl, so the check is built into the binary.
- GitHub Actions builds `linux/amd64` and pushes the tags `latest` and `sha-<commit>`. The `sha-` tag allows a rollback by pinning that tag in Portainer.

### 7.3 TrueNAS 24.10 (Electric Eel) specifics
- Create a dataset, e.g. `<pool>/apps/muellbot`, with the **"Apps" permission preset**. The owner is the built-in `apps` user (UID/GID 568).
- The container runs as **`user: "568:568"`**, so it can write to that dataset without any manual permission changes.
- The host path must be a dataset inside a pool. Mounting `/mnt` itself is rejected.

### 7.4 docker-compose.yml (in the repo root)
The file has **no `${...}` variables** (Portainer doesn't read `.env` files). Every value is written out; the three values the owner may have to change are the token placeholder, the data path (left of `:/data`) and the web port (left of `:8080`). See the file itself for the exact content and comments.
- Pick a host port that isn't in use yet. Ports 80 and 443 belong to the TrueNAS UI, and Portainer uses its own port.
- Don't forward this port on your router.
- **The real token must never be in the repo copy.** The file in Git keeps the placeholder `PASTE-YOUR-BOT-TOKEN-HERE`. The owner pastes the file into Portainer's Web editor and enters the token there. (A stack that is read from the Git repo can't keep a secret, since the file would have to contain it.)

### 7.5 Operations
- **Secrets:** the bot token lives only in the stack's Web editor in Portainer. It never goes in the repo.
- **Backups:** periodic ZFS snapshots of the dataset. SQLite runs in WAL mode.
- **Logs:** in Portainer under Containers → muellbot → Logs.

---

## 8. Operations: status web interface, privacy, abuse

### 8.1 Status web interface (LAN only)

**Purpose:** a simple page in your LAN that shows how many people use the bot, where they're from, and whether everything is working.

- **Technology:**
  - The same binary serves it with `net/http` and `html/template`. Templates and CSS are embedded with `embed`.
  - There's no JavaScript framework and no external CDN, so the page also works without internet access.
  - The page refreshes itself every 60 s (`<meta http-equiv="refresh">`).
- **Network:**
  - The container listens on `WEB_ADDR` (default `:8080`). Docker maps it to a host port of your choice, e.g. `8095`, so the page is at `http://<truenas-ip>:8095`.
  - Setting `WEB_ADDR=""` turns the web interface off.
- **No login, no HTTPS:** that's acceptable because it's only reachable inside your LAN. **Never** forward it on your router or put it behind a reverse proxy.
  - Because there's no login, the page shows **only totals**: never addresses, names, usernames or chat IDs.
  - City requests only show the city name and postal code.
- **CSRF protection:** the only write action is changing a city request's status. That POST is accepted only when the `Origin` header matches the `Host`. This stops other websites you visit from triggering it.

**Pages:**

1. **`/`: Dashboard**
   - **Overall status** as a traffic light, plus a list of checks, each 🟢/🟡/🔴 with a short reason:
     - **Telegram connection:** the last successful `getUpdates` was less than 2 minutes ago.
     - **Scheduler:** the last tick was less than 2 minutes ago.
     - **Database:** it answers, plus file size and schema version.
     - **One check per provider:**
       - status: 🟢 if the last attempt succeeded, 🟡 if it failed, 🔴 if `consecutive_fails ≥ 3` or the circuit breaker is active. Successful fetches can be days apart by design (§3.5), so their age alone is not a health signal
       - time of the last successful fetch
       - the number of failures in a row
       - the last error message
       - when the provider data reaches until (e.g. "aha: Daten bis 31.12.2026")
     - **Data coverage:** the number of addresses with **no** known pickup in the next 14 days. More than 0 is yellow.
     - **Unknown waste labels** seen in the last 30 days, with the raw label.
   - **Users:**
     - chats in total, and how many are active
     - private chats vs. groups
     - new in the last 7 and 30 days
     - paused
     - deactivated (the user blocked the bot, or it was removed from the group)
   - **By city:** chats per area/town (e.g. Hannover 41, Garbsen 6, Laatzen 3, Braunschweig 9, Hamburg 12, …), as a table with bars.
   - **By service:** chats per data source and per operator (e.g. aha 50, Remondis via aha 9, ALBA 9, Cederbaum 4), plus how many choices are still "unsure". The operator comes from `coverage.toml`, not from the DB.
   - **Coverage check** (§3.8): 🟢/🔴 per known dependency, e.g. "aha liefert Remondis-Termine".
   - **Activity:**
     - reminders sent today and in the last 7 days
     - the Done rate (share of pickup dates marked Done)
     - follow-ups and snoozes in the last 7 days
     - street input (§3.9): exact hits, suggestions shown, "Nicht dabei" chosen, provider fallback successful. Counts only, never the typed text
     - groups using the rotation, and the average number of members
   - **Charts:** server-rendered inline SVG, no JS. New chats per day (30 days) and reminders per day (30 days).
   - **System:**
     - version (git SHA), uptime, Go version
     - send queue length, and the age of the oldest waiting message
     - reminders sent **outside their window** today (yellow > 0, red > 1 %), the p95 delay against the planned slot, and the busiest minute (messages/min)
     - **window load:** a small bar chart showing how many reminders fall into each one-hour window. It shows which windows are popular.
     - Telegram errors in the last 24 h (429 = rate limited, 403 = blocked)
     - database: file size, WAL size, row counts of the main tables, time of the last backup
     - **provider load and refresh planner**, per provider:
       - fetches today against the daily budget
       - fetches planned for the next 14 days, as a small bar chart per day. This shows the spreading
       - addresses waiting for publication
       - probe status: the last probe and `published_until`
       - whether the circuit breaker is active
   - **Recent problems:** the last 50 warnings and errors with timestamps, from an in-memory ring buffer (a `slog` handler that also copies into the buffer). Messages must contain no personal data, and WARN/ERROR lines contain no chat IDs (see §8.2).
2. **`/requests`: city requests**
   - A table with the city, the postal codes given, the number of chats, and when the city was first and last requested.
   - Each row has a status (`open` / `planned` / `done` / `declined`) and small buttons to change it (plain HTML forms).
   - Sorted by number of chats. `done` and `declined` rows are folded away.
3. **`/healthz`:** returns `200 ok`, or `503` with the names of the failing checks. The Docker healthcheck uses this.
   - Only the Telegram connection, the scheduler and the database count toward health. A failing provider must **not** restart the container.
4. **`/api/status.json`:** the dashboard data as JSON, e.g. for Uptime Kuma or Home Assistant later.

**Where the data comes from:**
- Most numbers are computed live with SQL from the existing tables.
- A few counters can't be derived from them: snoozes, Telegram errors, and follow-ups per day. Those go into `stats_daily(day, key, count)`.
- Live health values (the last `getUpdates`, the last scheduler tick, the queue length) live in memory, in a small `health` struct guarded by a mutex.

### 8.2 Privacy (GDPR)
- Addresses are personal data. Store only what is needed.
- `/privacy` explains what is stored, and `/delete` erases it. This includes the chat's city requests.
- No message content is logged. Never log an address, a name, a username or typed text. **Chat IDs only at DEBUG level.** WARN/ERROR lines contain none, because they appear on the status page without a login.
- A short privacy notice goes in the README and the bot description.
- **The street matching runs entirely on our server** (§3.9). Whatever the user types is never sent to a third party. City websites only receive the confirmed street and house number.
- **Attribution for the street data:** "Straßendaten © OpenStreetMap-Mitwirkende (ODbL), via OpenPLZ" in `/help`, `/privacy`, the README and the status page.

### 8.3 Abuse protection
- Per-chat limits on the wizard and searches, so nobody can use the bot to hammer the providers. Defaults, configurable:
  - at most 5 setups or address changes per chat per day
  - at most 30 street searches per chat per hour
  - at most 20 interactive provider requests per chat per hour
  - when a limit is hit, a friendly message: "Bitte versuch es später noch einmal"
- Searches are cached for a short time.
- City requests are limited to 3 per chat per day.

### 8.4 Optional Telegram alerts
- If `ADMIN_CHAT_IDS` is set, the bot also messages those chats when:
  - a provider fails 3 times in a row,
  - an unknown waste type appears,
  - something panics.
- The web interface is the main tool. These alerts are only a push notification on top.

### 8.5 Credit
- The provider research builds on the MIT-licensed [hacs_waste_collection_schedule](https://github.com/mampfes/hacs_waste_collection_schedule). We write our own implementation and credit it in the README.

## 9. Milestones

| # | Status | Milestone | Content |
|---|---|---|---|
| M0 | ✅ done | Skeleton | Go module, config, slog + ring buffer, SQLite + migrations, **minimal web server** (`/healthz` and a bare status page: version, uptime, health checks, number of chats), Dockerfile, compose, CI (test, vet, GHCR push) |
| M1 | ✅ done (live test pending, see §11.5) | First provider + menu + setup | UI basics (callback router, screens, wizard sessions, paging, ForceReply), ICS parser, **coverage registry** with the Region Hannover areas and PLZ (§3.6), **street index + fuzzy matching + "Meintest du" screen** with the `make coverage-data` tool (§3.9), `chat_sources`, **Hannover (aha)** adapter with fixtures and street cache, including the HTML table for the year change, PLZ-first setup wizard (§4.2), home menu, Termine, `/next`, `/week`, **city requests** (bot flow + list on the status page), i18n de/en, bot descriptions and command menus |
| M2 | ✅ done (live test pending, see §11.7) | Reminders | Scheduler, several reminders with **time windows and fixed slots**, bin selection, catch-up, sender queue with priorities and jitter, pause, settings screen, **refresh planner** (spreading, probe, budget, circuit breaker, §3.5), nightly housekeeping and backup (§5.6), `seed` command plus benchmarks and query-plan tests (§5.7) |
| M3 | ✅ done (live test pending, see §11.9) | Done, snooze, follow-ups | Reminder message with buttons, message edit, snooze, follow-ups, only the newest message active, skip-after-done |
| M4 | ✅ done (live test pending, see §11.11) | Groups + rotation | Group setup, admin checks, copy settings into a group (deep link), rotation panel, mentions, rotation per pickup date |
| M5 | ✅ done (live test pending, see §11.13) | More cities + several services | **Hamburg** (SRH), **Braunschweig** (ALBA + **Cederbaum** as a bulk provider), the service choice and "Weiß nicht" flow with `Resolve` (§3.6), merged lines for two sources, nightly live tests including the coverage check (§3.8) |
| M6 | ✅ done | Full status web interface | All dashboard sections from §8.1 (users, cities, activity, provider health, coverage, SVG charts, recent problems), `/requests` with status buttons, `/api/status.json`, `stats_daily` counters |
| M7 | ✅ done (live test pending, see `docs/07-live-test.md`) | Public launch | Privacy/delete, abuse limits, optional Telegram alerts, README, final bot description and profile picture |

Each milestone can be deployed and tested on TrueNAS on its own.

---

## 10. Guides for the owner (written alongside the code)

The owner isn't a professional programmer, so each manual step gets a guide in `docs/`:

| Guide | Content |
|---|---|
| `docs/01-botfather.md` | Create the bot, get the token, set the commands, description and profile picture |
| `docs/02-truenas-dataset.md` | Create the dataset with the Apps preset |
| `docs/03-portainer-stack.md` | Create the GitHub image token, create the stack in the Web editor (token, data path and port are typed into the pasted compose file), update it, open and bookmark the status page |
| `docs/04-local-development.md` | Install Docker and make (Go itself isn't needed: `make` runs it in Docker, §11.1), run the tests (`make test`), run the bot locally against a test bot |
| `docs/05-troubleshooting.md` | Where the logs are, what typical errors mean, how to roll back to an older image |

- **Code style:** comments explain *why*, not just *what*. Each package has a short `doc.go` overview.
- **Makefile shortcuts:** `make test`, `make run`, `make lint`; later also `make fixtures` (refresh the saved test data from the live providers, M1) and `make coverage-data` (§3.9, M1). Every target runs Go in Docker (§11.1).
- **Two bots:** a separate test bot (its own token) for local experiments, so the live bot is never affected.

## 11. Implementation notes (for whoever builds this)

### 11.1 Developer machine (checked 2026-12-14)
- **Go is not installed locally. Don't install it.** Run every Go command in Docker through the Makefile:
  - Image: `golang:1.27-alpine` (current version: go1.27.5).
  - Run as `-u $(id -u):$(id -g)`, with `-v $(CURDIR):/src -w /src`.
  - Keep the cache in a named or home volume, e.g. `GOCACHE=/cache/build GOMODCACHE=/cache/mod HOME=/tmp`.
  - If `go` is later found on `PATH`, the Makefile should use it directly.
- Available tools: Docker 29.9, git 2.53, GNU make 4.4, `gh` 2.46 (logged in as `ctandi`, git over SSH).
- Not installed: `golangci-lint` and `sqlite3`. Use `go vet` and `gofmt -l`, or run golangci-lint through its Docker image.
- The project folder is a git repo (remote `git@github.com:ctandi/telegram-muellbot.git`, branch `main`); commit and push only when the owner asks.
- **Commit and push only when the owner asks for it.**

### 11.2 Versions to use (latest releases as of 2026-12-14)
| Component | Version |
|---|---|
| Go | 1.27 (`go 1.27` in go.mod) |
| Runtime base image | `gcr.io/distroless/static-debian13` |
| `actions/checkout` | v7 |
| `actions/setup-go` | v7 (with `go-version-file: go.mod`) |
| `docker/setup-buildx-action` | v4 |
| `docker/login-action` | v4 |
| `docker/metadata-action` | v6 |
| `docker/build-push-action` | v7 |

Go libraries: add them with `go get <module>@latest`, then **read the downloaded source or godoc before using the API**. Don't write calls from memory:
- `github.com/go-telegram/bot`. Check how commands in groups are matched: `/start@TonnenTickerBot` must work, and `/startfoo` must not. Use a command-entity match type if the library has one.
- `modernc.org/sqlite`
- `github.com/BurntSushi/toml`
- `github.com/PuerkitoBio/goquery`

### 11.3 M0 task list (skeleton)
1. `go.mod` with module `github.com/ctandi/telegram-muellbot`, plus `.dockerignore` and `.env.example`, listing every variable from step 2 with comments. **A `.gitignore` already exists**: keep it and extend it if needed.
2. `internal/config`: read the env variables:
   - `TELEGRAM_TOKEN` (required)
   - `ADMIN_CHAT_IDS` (comma-separated int64)
   - `DB_PATH` (default `/data/muellbot.db`)
   - `LOG_LEVEL`
   - `DEFAULT_TZ` (default `Europe/Berlin`)
   - `WEB_ADDR` (default `:8080`; empty turns the web interface off)

   Give clear error messages. Never log the token.
3. `internal/store`:
   - Open a writer pool and a reader pool exactly as in §5.4: pragmas set through the DSN, `_txlock=immediate`, one writer connection.
   - Apply migrations embedded from `internal/store/migrations/*.sql` (`go:embed` can't reach parent folders). They're tracked in `schema_migrations`, which the migration runner creates itself; it isn't part of 0001.
   - `internal/store/migrations/0001_init.sql` is the full schema from §5.3, copied exactly, including the indexes.
   - Add a test that opens a temporary DB, applies the migrations and checks that foreign keys and WAL mode are on.
4. `internal/i18n`: `de.toml` and `en.toml`, embedded. `T(lang, key, "name", value, …)` with `{name}` placeholders. If a key is missing, fall back to `de`, then to the key itself.
   - Add a unit test that fails when a key exists in one language but not the other.
5. `internal/bot`:
   - Start the bot with long polling.
   - `/start` and `/help` save or update the chat (type, language from `language_code`) and reply in that language. This is a placeholder until the M1 wizard.
   - On startup call `SetMyCommands` for `de` and `en`, so the owner doesn't have to set commands in BotFather. **M0 registers only `/start` and `/help`.** Later milestones add their commands.
6. `internal/health`:
   - A thread-safe struct holding the Telegram status, the last scheduler tick (M0: a 30 s ticker stands in for the scheduler) and the start time.
   - **Telegram OK** means a `getMe` call every 60 s succeeds, and there was no polling error in the last 2 minutes. A quiet bot gets no updates, so the time of the last update can't be the signal. Check in the library source how polling errors are reported (e.g. an error handler option).
   - An `slog` handler that copies WARN and ERROR records into a ring buffer of 50 entries.
7. `internal/web`, minimal for now (the full dashboard is M6):
   - `/healthz` returns 200 or 503 based on the Telegram status, the tick age and a DB ping.
   - `/` shows a plain HTML status page: version, uptime, the health checks as 🟢/🔴, the number of chats (private/group), and the recent problems from the ring buffer.
   - Embedded template and CSS. Build the layout so M6 can extend it.
8. `cmd/muellbot/main.go`:
   - Wire everything together, with graceful shutdown on SIGTERM. Stop the bot, the web server and the DB in order.
   - Add the `healthcheck` subcommand: it takes the port from `WEB_ADDR` (`net.SplitHostPort`, so `:8080` and `0.0.0.0:8080` both work), GETs `http://127.0.0.1:<port>/healthz` with a 3 s timeout, and exits 0 or 1. If `WEB_ADDR` is empty (web interface off), it pings the DB instead and exits 0 if that works. Distroless has no shell or curl.
   - Add `-X main.version` via ldflags.
9. `Dockerfile`: multi-stage (`golang:1.27-alpine` → `gcr.io/distroless/static-debian13`), `CGO_ENABLED=0`, `-trimpath -ldflags "-s -w -X main.version=…"`, `USER 568:568`, `HEALTHCHECK --interval=30s --timeout=5s --start-period=30s CMD ["/muellbot","healthcheck"]`.
10. `docker-compose.yml` as in §7.4.
11. `.github/workflows/ci.yml`:
   - On a pull request or push: `gofmt` check, `go vet`, `go test ./...`.
   - Only on a push to `main` or a `v*` tag, and only after the tests pass: build and push to `ghcr.io/ctandi/telegram-muellbot` with the tags `latest` (main only), `sha-<short>` and the semver tag.
   - Set `permissions: { contents: read, packages: write }`. Setting only `packages` would drop `contents: read`, and checkout of the private repo would fail.
   - Use the action versions from §11.2.
12. `Makefile`: `test`, `vet`, `fmt`, `lint` (gofmt check + go vet for now), `build`, `run` (loads `.env`, keeps the DB in `./data`, publishes the web port as 8095), `docker` (local image build), and `tidy`. **Every Go target runs in `golang:1.27-alpine` via Docker** (§11.1), unless `go` is on `PATH`.
13. `README.md`: what the bot is, a short architecture summary, links to `docs/`, and the credit (§8.5).
14. Guides `docs/01`–`docs/04` from §10, written click by click for a non-programmer.
    - `01-botfather.md`: the bot is already registered, so cover getting and protecting the token and revoking it if it leaks. Keep group privacy mode **on** (the bot only needs commands and button presses). Allow the bot to be added to groups. Optionally a profile picture and description.
15. **Done when:**
    - `make test` passes in Docker.
    - `make docker` builds an image under 25 MB.
    - The container starts locally with a *test bot token*, answers `/start` in German and English, and reports itself healthy.
    - The status page at `http://localhost:8095` shows the health checks and the chat count. `/healthz` returns 200.

### 11.4 M0 result and notes for the next milestones

**Status:** ✅ done. On 2026-12-14 the owner ran the image with a **test bot** token (`docker-compose.test.yml`, git-ignored): the bot answered `/start` in German with the language button, as intended. Still unchecked on real systems: the GitHub Actions run (first push) and the Portainer/TrueNAS steps.

**What was checked without a token:** all tests (`make test`: config, store, i18n, health, web, bot, screens, healthcheck); the Docker image (17.6 MB, runs as 568:568, creates its database on a volume, stops in < 1 s with exit code 0, restarts with the existing data); `make run` with a fake token (status page up, `/healthz` 503 with "unhealthy: Telegram" as it should be, Ctrl+C shuts down cleanly). `/start`, the language button, the command menu and `/start@BotName` are tested against a **fake Telegram server**.

**Not run yet:** the GitHub Actions workflow (it runs on the first push), and the Portainer/TrueNAS guides (written from the plan and the research; the exact menu names in the TrueNAS and Portainer UIs were not verified on the real systems).

**Small differences from the task list:**
- M0 also has the **language button** on the welcome message (§4.2), so German and English can be tried without changing Telegram's language. It's offered in private chats only; in groups it becomes an admin setting in M4.
- `make golden` (rewrites the screen reference files) and `make test TESTFLAGS=-count=1` (no cache) were added.
- `docs/05-troubleshooting.md` was not written separately; the troubleshooting tables are in `docs/03-portainer-stack.md`.

**Facts about the libraries (go-telegram/bot v1.32.0, modernc.org/sqlite v1.64.0), read from their source:**
- Command handlers: `MatchTypeCommandStartOnly` accepts `/start` and `/start@BotName` (after a successful `getMe`), and rejects `/startfoo`.
- **The library's default update handler prints every unknown update (message text and names) with `log.Printf`.** `bot.New` replaces it with an empty one. Never remove that, and never log updates.
- `tg.New` calls `getMe` itself and fails if Telegram is down. M0 uses `WithSkipGetMe()` and does its own retrying `getMe` loop (`internal/bot`).
- Requests are sent as `multipart/form-data`; nested values (`reply_markup`, `commands`) are JSON text fields. The fake server in `internal/bot/bot_test.go` shows how to read them. `Options.Synchronous` makes `ProcessUpdate` run handlers in the calling goroutine, for tests.
- An editing a message with unchanged content gives the error "message is not modified". Ignore that one.
- **ForceReply** can't be added by editing a message (§4.1). M1's text steps have to send a new prompt.
- SQLite DSN: `path?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&…&_txlock=immediate`. `RETURNING` works. Every pragma in §5.4 was verified in a test, for both pools.
- **The bot token appears in every Telegram URL, and Go's network errors print URLs.** The logger (`internal/health/logging.go`) masks the token as `[geheim]` in messages and attributes. A test checks this, and was checked to fail when the masking is switched off. All logging has to go through this logger (never `fmt.Print` or the standard `log`).

**Conventions that exist now:**
- Screens: `internal/bot/screens`, pure functions plus golden files in `testdata/`. New screens follow the same pattern.
- Texts: only through `i18n.T(lang, key, "name", value)`. The tests fail if a key exists in only one language.
- Bot tests: build a rig like `newRig` in `internal/bot/bot_test.go` (fake Telegram + temporary database).
- Migrations: add `internal/store/migrations/000N_name.sql`. Never edit 0001. Keep §5.3 in the plan in sync as long as it is the reference.

### 11.5 M1 task list (Hannover, setup wizard, menu, city requests)

Decided on 2026-12-14: the owner approved starting without a separate OK and wants few manual tests (CLAUDE.md). Test address for fixtures: **Neues Rathaus, Trammplatz 2, 30159 Hannover** (public). Dates are kept as `"YYYY-MM-DD"` strings (the database format), not `civil.Date`, to avoid a dependency.

**Packages and contracts (written first, so parts can be built in parallel):** `internal/waste` (types, bits, emoji), `internal/provider` (interface and shared types, §3.1), `internal/coverage` (registry types).

1. **`internal/streets` + `internal/coverage` + `make coverage-data`** (§3.6, §3.9): downloader/filter for the OpenPLZ `streets.csv`, `streets.csv.gz` and `zips.gen.toml`, the registry loader with the 21 Region-Hannover areas (Hannover city + 20 municipalities), normalization, Kölner Phonetik, Jaro-Winkler/trigram scoring, the decision logic (exact / suggestions / none / widen to the municipality), the test corpus and a benchmark.
2. **`internal/ics` + `internal/provider/aha`** (§3.4): ICS parser, aha adapter (`Resolve`, `NextStep` for the Ladeort, `SearchStreets`, `Fetch`) with the street-list cache, the HTML table fallback for the year change, offline fixtures from the public address, `make fixtures`, a `live` build-tag test.
3. **Store:** `addresses`, `pickups`, `chat_sources`, `wizard_sessions`, `city_requests`, `street_cache`, chat setup fields; `EXPLAIN QUERY PLAN` tests for the hot queries (pickups per address and day range; wizard session by user; city request counts).
4. **UI basics (`internal/bot`):** callback router (`<area>:<action>[:<arg>]`), screens as pure functions with golden tests, wizard sessions (30 min expiry, expired buttons), selective ForceReply text steps, paging, friendly dates.
5. **Setup wizard** (§4.2 steps 1–6 and 8; step 7, reminders, comes with M2): PLZ, bins, street + house number with "Meintest du", Ladeort choice, confirm screen. Reminder windows are only *offered* from M2 on.
6. **Home menu, Termine** (by date / by bin), `/next`, `/week`, `/menu`, `/address`, `/bins`.
7. **City requests** (§4.8) and the list on the status page (counts per city only).
8. **Bot descriptions and command menus** (de/en), `/help` with the OSM credit.
9. **Docs:** update `docs/01-botfather.md` if commands changed; README.

**Done when:** all automated tests pass (`make test`), the image builds, a scripted conversation against the fake Telegram server goes from `/start` through PLZ, address and confirm to the menu and `/next` with the fixture data, and a PLZ outside the coverage leads to a stored city request that shows up on the status page. *Live Telegram and live aha are checked together in one owner test round after M2.*

**M1 result (2026-12-14).** Built and tested offline: `make test` passes (all packages), the image is 18.4 MB and starts with the embedded street index and registry. The conversation `/start` → PLZ → bins → address → "Trotzdem suchen" → aha street list → confirm → menu → `/next` runs in `internal/bot/e2e_test.go` with the **real** coverage registry, street index and aha adapter against the recorded aha pages (only Telegram and the website are fake). The owner's live test with a real bot and the live aha site is planned as one round after M2 (CLAUDE.md: few manual tests).

**Differences from the plan, and facts the next milestones need:**
- **Test address:** the Neues Rathaus (Trammplatz 2) is **not in aha's street list** and also not in the OpenStreetMap extract. The fixtures use **Opernplatz 1, 30159 Hannover** (and Rathausplatz 1, Garbsen for the Remondis note). Trammplatz is used in tests as the "street missing everywhere" example.
- **Real streets can be missing from the index** (Opernplatz 1 in 30159 is one). The "Trotzdem suchen" path into the provider's own list therefore matters in practice, not just in theory.
- **aha schedule identity:** the Key is `aha:<gemeinde key>:<ladeort without trailing space>`, e.g. `aha:hannover:02105-0001`. aha's Ladeort ids follow the house number (`-0001` for No. 1, `-0002` for No. 2), so **neighbours share a schedule far less often than §3.5 assumed.** Plan the refresh load for roughly one fetch per address, not per street. The multi-Ladeort question (`<select name="ladeort">`) never appeared in about 15 live tries; its handling is tested only against a hand-written fixture.
- **aha details:** Params are `gemeinde, von, strasse (full ID@Label@Ortsteil), hausnr, hausnraddon, ladeort`. `Resolve` returns an empty Key; the Key exists after `NextStep`. `Fetch` makes 2 requests (page + ICS). Table labels carry suffixes ("Restabfall 660/1.100 Liter"), so the label mapping matches on prefix. The ICS covers only the rest of the current year and includes today; the table dates bridge into January. The adapter logs nothing; warn about `waste.Other` at the call site (M2 refresh code).
- **`NextStep` returns `(Step, Address, error)`** (3 values), not the 2 values written in §3.1. `provider.go` is the reference.
- **Street matching values** (measured on the real index with ~17,500 generated typos and 3,000 random strings): `SuggestThreshold` 0.75, **`WidenThreshold` 0.92 (plan: 0.85)**, phonetic bonus **0.05 (plan: 0.10)**, plus a trigram gate (JW capped at 0.6 below trigram 0.25) and a minimum key length of 3. One match takes ~0.3 ms. Result carries `Widened` and `RegionalKey`.
- **Dates are `"YYYY-MM-DD"` strings**, not `civil.Date`. Session expiry uses the bot's clock (`SessionByUser/ByMessage/DeleteExpiredSessions` take `now`).
- **Private chats only in M1.** Groups get a short hint and `/next`, `/week`, `/menu` once someone has set the chat up; group setup, admin checks and ForceReply with `selective` come with M4.
- **Setup step 7 (reminders) is not in the wizard yet:** the "done" screen says reminders come with the next update. M2 adds the step.
- **Bin choices:** `chats.types_mask` (what the chat wants) and `chat_sources.types_mask` (what a schedule provides) are intersected when pickups are read (`Store.ChatPickups`).
- **Only Region Hannover** (21 areas) is in the registry and index. Hamburg and Braunschweig need entries in `coverage.toml` plus `make coverage-data` in M5.
- **New dev commands:** `make coverage-data` (downloads the 55 MB OpenPLZ file into `./.cache/`, rewrites `streets.csv.gz` and `zips.gen.toml`, deterministic; `ARGS=-refresh` forces a new download) and `make fixtures` (re-records the aha pages, ~10 requests, one per second). `go test -tags live ./internal/provider/aha` checks the real site.
- **M2 must add:** the nightly cleanup of expired wizard sessions (`DeleteExpiredSessions`) and of addresses with `unused_since` set (the wizard stores a new address's dates before the chat is linked), and the sender queue's handling of blocked chats (`403`).

### 11.6 M2 task list (reminders, scheduler, refresh planner, housekeeping)

Decided while planning M2 (2026-12-14):
- **One time zone for the scheduler:** all reminder times are minutes since midnight in `DEFAULT_TZ` (Europe/Berlin). `chats.tz` stays in the schema but is not used yet (everybody is in Germany).
- **The reminder message has no buttons yet** (M3 adds "Rausgestellt", snooze and follow-ups). The follow-up settings (interval, until, skip-after-done) can already be set, so M3 only has to use them.
- **Catch-up needs no cursor for correctness:** `reminder_log` prevents duplicates. The cursor (`meta.scheduler_cursor`) only decides *which minutes* are looked at, so a reminder created at 18:30 for the 15–16 window does not fire "for the past".
- **Sender:** all `sendMessage` calls go through one queue with two priorities (§6). Edits and callback answers go directly (they are not the rate-limited kind of traffic in practice).

Parts, with owners as built:
1. **Store, reminders:** `reminders` (max 5 per chat), FNV-1a slot (§4.5), due-reminders query (cursor window, `reminder_log` check, source/chat/reminder masks, pause), `reminder_log` insert-before-send, `scheduler_cursor`, pause (`paused_until`), settings fields.
2. **`internal/scheduler`:** minute loop (30 s tick), catch-up (≤ 24 h back, late until 09:00 on the pickup day), one message per reminder and pickup day listing every bin, stats counters (`reminders_sent`, `reminders_late`), heartbeat for the health check (replaces the M0 stand-in ticker).
3. **`internal/sender`:** two priorities, ~25 msg/s overall, 1 msg/s per chat, 20/min per group, 429 pauses the queue, 403 marks the chat inactive, metrics (oldest waiting age, p95 delay, sent outside the window, peak per minute).
4. **Bot UI:** reminders screen (list, add, edit, delete), setup step 7 (presets, "other window"), pause screen, settings screen (language, follow-up interval and cut-off, skip-after-done), home menu buttons, `/reminders` `/settings` `/pause` `/resume`, command menu update.
5. **`internal/refresher`** (§3.5): `next_refresh_at` spreading (`horizon`, `verify`, `retry` with backoff, `wait`), probe for block providers (aha), daily budget (300) and per-provider pacing (aha 1 request / 5 s), night window 01:00–05:00 for routine fetches, circuit breaker (3 different addresses failing → 6 h pause), change detection (`schedule_changed`), unknown labels warned once.
6. **`internal/housekeeping`** (§5.6): nightly 03:30 cleanup, hourly cleanup of sessions and copy tokens, `VACUUM INTO` backup (keep 7), `PRAGMA optimize`.
7. **Performance and spreading tests** (§5.7): `muellbot seed --chats N`, benchmarks (due reminders < 20 ms at 10,000 chats), `EXPLAIN QUERY PLAN` tests for every hot query, spreading tests with a fake clock (100 Hamburg addresses over ≥ 5 days; 500 waiting aha addresses → 0 fetches until the probe sees news, then spread over 5–10 days; 10,000 reminders in one window → no minute above 3 %).

**Done when:** `make test` passes; a scripted conversation sets up a reminder, a fake clock advances to its slot and the fake Telegram receives the reminder text exactly once (also after a simulated restart); the spreading and performance tests pass; the image builds and starts. *Live check with the real bot comes in the owner test round after M2.*

### 11.7 M2 result and notes for the next milestones

Built (2026-12-14): reminders in time windows with fixed slots, setup step 7 (presets), pause, settings, scheduler with catch-up, send queue, refresh planner and refresher, housekeeping and backup, `muellbot seed`, "Heute" block on the status page. `make lint` and `make test` pass; the image is 19 MB and starts and stops cleanly. **`docker-compose.yml` did not change**, so nothing has to be copied into Portainer.

**Differences from the plan and things learned:**
- **Slow query found by the load test (§5.7):** the due-reminders query started from the `pickups_day` index and looked at every address's pickups of the day for every reminder (minutes of CPU at 10,000 chats). It now uses `CROSS JOIN` to force reminder → chat → its address → that address's pickups: about 2 ms. Keep the `CROSS JOIN` and its comment; `TestDueRemindersStayFastWith10000Chats` guards it (limit 100 ms, goal 20 ms).
- **Shutdown must not lose reminders:** the scheduler logs a reminder *before* sending. If the queue is stopped while the message still waits, `OnDone(ErrStopped)` removes the log row **and moves the scheduler cursor back** to just before the slot (removing the row alone would not help, because the scan only looks at minutes after the cursor).
- **Housekeeping:** deleting a chat (CASCADE) does not set `addresses.unused_since`, so the chat-delete step marks addresses that lose their last follower first; they are removed 30 days later. `reminder_log` and `pickup_notices` have no index on their date column: their nightly delete scans the table. That is fine up to millions of rows; add an index in a numbered migration if it ever gets slow.
- **Backup:** `VACUUM INTO` is refused on the read-only pool, so `Backup` takes one reader connection, makes it writable for the copy and switches it back (or discards it). Backups are written to `<folder of the database>/backups/muellbot-YYYY-MM-DD.db`, 7 are kept. On a fresh start after 03:30 the nightly job runs right away.
- **Send queue:** 403 calls `OnForbidden` once per message (the callback, `DeactivateChat`, is idempotent). 429 pauses the whole queue. Bulk messages are retried 3 times on network or 5xx errors; interactive ones never. Menus and wizard steps go through the queue as `Interactive` (before reminders); edits and callback answers go directly.
- **Refresher decisions (new, not in §3.5):**
  - **21-day margin (`MinNewData`):** a waiting aha address counts as "newer data is out" only if the provider's published end is ≥ 21 days beyond the address's own end. aha's web page also shows the next 3 dates, which creep a few days past the end of the year's file; without the margin every creep would wake all waiting addresses.
  - **Verify vs. horizon window:** if a 28–42-day verify would reach into the horizon window, the planner goes straight to a spread horizon fetch (rolling providers) or to "wait" (block providers), instead of a verify squeezed to the window start, which would pile up.
  - **Spread length:** if at least a day of the horizon window is left, the spread uses what is left; otherwise `clamp(days_left − 4, 1, 10)` days. Planned moments in windows ≥ 2 days are placed inside the 01:00–05:00 night window up front.
  - **Probe:** the address with the most followers; every 3–5 days, daily when ≤ 14 days of data are left, every 6 h when ≤ 2 are left. `published_until` (never goes backwards) lives in `provider_state`. A release check also runs at the first tick after every start, so a restart cannot strand addresses in "wait".
  - **Budget:** the daily budget counts every background fetch, including retries. Counters are `stats_daily` keys `fetches_<provider>`, `fetch_ok_<provider>`, `fetch_fail_<provider>` and `schedule_changed`. `ApplyFetchOK` replaces only pickups from today on (catch-up reminders may still need yesterday's).
  - **Not built yet:** bulk providers (`BulkFetcher`, Cederbaum) come with **M5**. The status page can read `GetProviderState` (pause, consecutive fails, published_until, last probe) in **M6**.
- **Refresher wiring:** the wizard reports each new schedule through `bot.Options.OnNewSchedule`, and `main.go` calls `Refresher.Replan` (SavePickups alone only plans "28–42 days ahead", which can be after the dates end). Tests with a fake clock prove both spreading scenarios of §3.5 (100 rolling addresses spread over ≥ 5 days and fetched ≥ 3 days before the dates run out; 500 waiting aha addresses cause 0 fetches until the probe sees news, then spread over 5–10 days, most urgent first), the night window, the daily budget, the circuit breaker and change detection.
- **Settings screen** already shows the follow-up options ("Nachfassen", "Nicht mehr nachfassen nach", "Danach keine weiteren Erinnerungen"), but nothing uses them until **M3**.
- **Groups** do not get `/reminders`, `/settings`, `/pause` or `/resume` before **M4** (the handlers ignore them there).
- **Status page:** only the "Heute" counters were added (`reminders_sent`, `reminders_late`, `reminders_dropped_late`, `reminders_dropped_queue`, `tg_429`, `tg_403`). The full dashboard (send queue age, p95 delay, WAL size, last backup, refresh plan) is **M6**; `sender.Stats()`, `store.WALSize` and `meta.last_backup_at` are ready for it.
- **Load tool:** `muellbot seed --chats N` / `--clean` (fake chat IDs from 4·10¹⁵ upwards, never real people). Never run it against the live database.

**Owner test round after M2 (one round, bot + aha live):**
1. Start the test stack (`docker compose -f docker-compose.test.yml up --build`), send `/start` to the test bot, and set up your address. At the new last step choose "🌆 Vorabend 18–19 Uhr" (or any window) and press "Weiter".
2. Open `/reminders`: add a second reminder, change it, delete it.
3. To see a reminder arrive without waiting: pick the window that contains the **current hour**, for the **day before a pickup**. Reminders fire at the chat's fixed minute inside the window, so wait for that minute (the list does not show it; the bot sends within the hour). Check the message text and that it arrives once.
4. Try `/pause` → "3 Tage", look at the menu line, then `/resume`.
5. Open http://localhost:8095: the "Heute" block shows the reminder counters; the log must show no addresses or names.
6. Stop with `Ctrl+C` and start again: no duplicate reminder.

### 11.8 M3 task list (Rausgestellt, snooze, follow-ups)

Decided while planning M3 (2026-12-14):
- **Buttons on every reminder message:** `[✅ Rausgestellt] [⏰ In 1 Std. nochmal]`, also on the morning-of-pickup reminders. Callback data is `d:ok:<YYYYMMDD>` and `d:snz:<YYYYMMDD>` (the pickup day), so the press finds its `pickup_notices` row without a session.
- **Who may press:** anyone in the chat. In private chats the "done" text has no name (`✅ Erledigt um 19:42`); in groups (M4) it says `✅ Erledigt von Anna um 19:42`. The name is stored in `done_by_name` but never logged.
- **Follow-ups ("Nachfassen") apply only to messages sent on a day before the pickup.** The rule is "sent on a local day earlier than the pickup day". After each sent reminder or follow-up the next follow-up is planned at *sent time + interval*, if that is still on the same local day, not after `nag_until_min`, and `nag_interval_min > 0`. A follow-up lists *all* the chat's bins of that pickup day (the notice has no reminder id).
- **Snooze** plans a message exactly 1 hour ahead (toast "Okay, ich melde mich um 20:42"), also after the cut-off, but never after 09:00 on the pickup day. Only the *newest* message can be snoozed; older ones answer "Das ist eine ältere Erinnerung" and lose their buttons.
- **Only the newest message has live buttons.** When a new reminder or follow-up for the same (chat, pickup day) has been sent, the buttons of the previous one are removed (`editMessageReplyMarkup`, direct, not through the queue).
- **Done** edits the message to the "erledigt" text without buttons, stops follow-ups, and removes the buttons of the active message too if it is a different one. With `skip_after_done` on (the default) later regular reminders for the same pickup day are not sent (they are filtered in the due query).
- **No duplicate follow-ups, no lost ones:** like reminders, a follow-up is *claimed* (`next_nag_at` set to NULL where it still has the expected value) before it is queued; if the queue is stopped, the claim is undone. Pause, an inactive chat or a passed 09:00 deadline clear a pending follow-up.
- **No new migration:** `pickup_notices` from §5.3 has every column needed.

Parts:
1. **Store (`internal/store/notices.go`):** `NoticeSent` (upsert, returns the previous active message), `GetNotice`, `MarkDone`, `Snooze`, `DueNags`, `ClaimNag`, `RestoreNag`, `ClearNag`; the due-reminders query skips pickup days that are done (when `skip_after_done`); `EXPLAIN` tests for the new queries.
2. **Screens:** reminder message and follow-up message with the two buttons, the "erledigt" text, toasts; golden tests, both languages.
3. **Scheduler:** the reminder message gets its buttons and a `pickup_notices` row when it was sent; a second step finds due follow-ups every 30 s, claims and queues them; stats `followups`, `snoozes`, `done_pressed`; the old message's buttons are removed after the new one went out.
4. **Bot:** `d:` callback handler (Done, snooze, stale buttons), `StripKeyboard` for the scheduler.
5. **Tests:** fake clock scenarios (reminder → follow-ups at the interval until the cut-off → Done stops them; snooze; restart safety; paused chat; deadline), bot tests for the buttons, the load test still passes.

**Done when:** `make test` and `make lint` pass; a scripted scenario shows reminder, follow-ups, snooze and Done as described; the image builds. Live check in the next owner test round.

### 11.9 M3 result and notes for the next milestones

Built (2026-12-14): the two buttons under every reminder, "erledigt" edit, snooze, follow-ups, only the newest message with live buttons, skip-after-done. `make lint`, `make test` and the race detector pass; the image is 19 MB; the 10,000-chat load test is unchanged (p95 under 1 ms). **`docker-compose.yml` did not change.**

**How it behaves (as built, see §11.8 for the reasoning):**
- Every reminder and follow-up carries `[✅ Rausgestellt] [⏰ In 1 Std. nochmal]` (callback data `d:ok:YYYYMMDD` / `d:snz:YYYYMMDD`, 13 and 14 bytes).
- After a message is sent, the scheduler writes the `pickup_notices` row (active message, next follow-up) and removes the buttons of the previous message of that pickup day.
- Follow-ups: one interval after the last message, same local day, not after the cut-off, only for messages sent on a day before the pickup; the first reminder counts too. With the defaults (60 min, until 22:00) a reminder at 18:52 gets follow-ups at 19:52, 20:52 and 21:52. A follow-up lists all the chat's bins of that day.
- Snooze: exactly 1 hour later, only on the newest message, not after 09:00 on the pickup day ("Dafür ist es zu spät"); it replaces the planned follow-up, and regular follow-ups continue one interval after the snoozed message.
- Done: edits the message (`✅ Erledigt um 19:42`, with a name in groups), stops follow-ups, removes the buttons of the active message if it is another one, and suppresses later reminders of that pickup day while `skip_after_done` is on (filter in the due query, still a primary-key lookup).
- Claim before send: a follow-up is claimed (`next_nag_at` → NULL) before it is queued and restored if the queue is stopped, so a restart neither loses nor repeats it. Pause, an unreachable chat or the 09:00 deadline clear a pending follow-up.
- New counters in `stats_daily`: `followups`, `snoozes`, `done_pressed` (shown under "Heute" on the status page).

**For M4 (groups):** the "Done" text already uses the name of the person who pressed (`src.name`, stored in `pickup_notices.done_by_name`, never logged). `duty_user_id` in `pickup_notices` is still unused. Press handling for `d:` is not limited to private chats. The settings screen (follow-up interval, cut-off, skip-after-done) is private-chat only until M4 adds group settings.

**Not done / decisions to remember:** follow-ups do not look at the single reminder's bin selection (the notice has no reminder id); the text of the snoozed message is the follow-up text; there is no limit on the number of snoozes (each one needs the previous message to be the newest and the time to be before 09:00 on the pickup day).

**Owner test round after M3 (bot + aha live, about 10 minutes):**
1. Restart the test stack (`docker compose -f docker-compose.test.yml up --build`). In `/settings` choose "30 Min" and "23:00" so you don't wait long.
2. In `/reminders` add a reminder for **"Am Vortag"** in the window of the **current hour** (it needs a pickup tomorrow; check `/next`). Wait for the message: it must show the two buttons.
3. Don't press anything: after about 30 minutes a message "⏰ Nochmal zur Erinnerung …" arrives and the buttons of the first message disappear.
4. Press **"⏰ In 1 Std. nochmal"** on the newest message: the toast names the time. Press **"✅ Rausgestellt"**: the message turns into "✅ Erledigt um …" without buttons, and no more follow-ups come.
5. Check http://localhost:8095: "Heute" shows the follow-up, snooze and done counters.

### 11.10 M4 task list (groups and duty rotation)

Decided while planning M4 (2026-12-14):
- **No new migration:** `chats` (type, `rotation_next`), `rotation_members`, `copy_tokens` and `pickup_notices.duty_user_id` from §5.3 already hold everything.
- **Who may change things in a group:** only group admins (anonymous admins count). Checked with `getChatMember`. Only a "yes" is cached (10 minutes per chat and user): a "no" or a failed lookup is not cached, so somebody who was just made an admin works at once. Viewing (menu, dates, rotation panel), "Rausgestellt", snooze, and `/join` `/leave` are open to everybody. A non-admin who presses a settings button gets the toast "Nur Admins können das ändern"; a non-admin who types a settings command gets that sentence as a short reply. One central rule (`needsAdmin(data)`) decides which buttons are admin-only.
- **Group setup = the same wizard**, started by an admin from the greeting's `[⚙️ Einrichten]`. Only the admin who started it can press its buttons (toast "Das ist nicht deine Einrichtung"). Text steps use a `ForceReply` with `selective: true`, and the prompt mentions the person (`tg://user?id=…`, HTML), which is what makes "selective" work for a button press. The bot tries to delete typed answers (works only if it is an admin there; failure is silent). City requests stay private-only (a button in a group answers "Das geht nur im privaten Chat mit mir").
- **The bot greets a group when it is added** (`my_chat_member`), and marks a chat inactive when it is removed or blocked (`left`/`kicked`). Supergroup migration (a group turning into a supergroup gets a *new chat ID*) is **not** handled in M4; it is noted for M7 (§12).
- **Copy settings:** `[👥 Auch in einer Gruppe nutzen]` (end of setup, and in the settings) → screen with a URL button `https://t.me/<bot>?startgroup=copy_<token>`. The token is created when the button is pressed (22 characters, valid 1 hour, single use) and can only be used by the person who made it (the private chat ID equals their user ID), who must also be an admin of the target group. It copies address, bins, reminders, follow-up settings and language in one step. `/start copy_…` is the entry point in the group.
- **Rotation (§4.7):** `rotation_members.position` may have gaps. The next person is the one with the smallest `position >= rotation_next`, wrapping to the smallest overall; after assigning, `rotation_next = position + 1`. The duty person for a pickup day is assigned **once, when the first reminder for that day is queued** (`pickup_notices.duty_user_id`), so it moves on every pickup date whether or not somebody pressed Done; second reminders and follow-ups of that day name the same person. Chats without members have no duty line. "Weiterschieben" skips the person who is next. Display names are the Telegram first and last name, cut to 40 characters, stored only for the mention (never logged).
- **Reminder message with duty** is sent with `parse_mode=HTML`: the whole text is HTML-escaped, the last line is `👤 Dran ist: <a href="tg://user?id=…">Name</a>`. Messages without duty stay plain text.
- **Commands:** new `/join` (`/dabei`), `/leave` (`/aussteigen`), `/rotation` (`/rotation`). Menus: groups see `menu next week join leave rotation help`; group admins additionally `reminders bins pause resume settings address` (scope `all_chat_administrators`); private chats unchanged.

Parts:
1. **Store:** `internal/store/rotation.go` (list, join, leave, move, skip, `AssignDuty`, `DutyFor`, `NextDuty`), `internal/store/copy.go` (create/consume token, `CopySettings`); tests incl. `EXPLAIN`.
2. **Bot infrastructure:** bot username from `getMe`; `isAdmin` with cache; `needsAdmin` gating in `onCallback` and for group commands; `my_chat_member` handler.
3. **Group setup:** greeting screen, wizard in groups (owner check, selective ForceReply with mention), offer of `[🙋 Ich bin dabei]` at the end; home menu with `[👥 Rotation]` in groups.
4. **Copy settings:** `grp:` callbacks, deep link, `/start copy_<token>` handler.
5. **Rotation UI:** panel, reorder, join/leave/skip, commands.
6. **Scheduler:** duty assignment and mention line (reminders and follow-ups).
7. **Command menus** for groups and group admins (de/en).
8. **Tests and guide:** unit and scripted tests (fake Telegram with admin answers), `TestEveryCommandIsReachableFromTheMenu` extended for groups, `docs/05-test-groups.md` (how the owner tries it with a test group).

**Done when:** `make test` and `make lint` pass; scripted scenarios show: bot added to a group → greeting → admin sets up → non-admin presses are refused; copy via `/start copy_…` works once and only for its creator; three members join, three pickup days later each was named once in turn; the image builds. Live check in the next owner test round (needs a test group).

### 11.11 M4 result and notes for the next milestones

Built (2026-12-14): groups with admin-only settings, the duty rotation, and copying settings from a private chat. `make lint`, `make test` and the race detector pass; the image is 19 MB; the 10,000-chat load test is unchanged. **`docker-compose.yml` did not change.** No new migration.

**What is different from the plan (§4.7 / §11.10):**
- Only a "yes" from `getChatMember` is cached (10 minutes). A first version cached the "no" as well; a test showed that somebody who was just made an admin would then be refused for 10 minutes.
- The group greeting is the normal `Welcome` screen with a `[📍 Adresse einrichten]` button (shown to everybody, usable by admins). No separate group greeting text.
- `/address` in a group is admin-only, like the other settings commands. `/start copy_<token>` also needs the sender to be an admin of the group **and** the creator of the token; the admin check comes first, so a refused attempt does not use up the token.
- The rotation commands answer with the rotation panel (a new message) after joining or leaving, not a one-line confirmation.
- `Screen.HTML` (json-hidden when false) marks screens written for `parse_mode=HTML`; only reminders with a duty line use it. `screens.WithDuty` escapes the whole text and the name (tested with a name like `Ben <b>&`).
- Follow-ups use `DutyFor`; if the person left the rotation since, the duty line is simply left out.

**How it behaves:** see §11.10 for the rules and `docs/05-test-groups.md` for what the owner tries. Callback prefixes: `rot:join|leave|skip|ord|sel:<id>|up:<id>|dn:<id>`, `m:rot`, `grp:copy`. Command menus: 3 scopes (private, groups, group admins) x de/en/other = 9 `setMyCommands` calls.

**Known limits, all noted in the guide:**
- Typed answers in a group (including the address) stay visible to the members unless the bot is a group admin with the right to delete messages. The setup text in a group should therefore say so (open: add one sentence to the group address prompt in M7's privacy pass).
- Anonymous admins can press buttons, but cannot answer the setup by reply (Telegram does not say who they are).
- Supergroup migration is not handled (§12, item 2).
- The `/join` list is limited by nothing except Telegram's message length (a group with hundreds of members who all join would exceed it). Add a cap (e.g. 50) with the abuse limits in M7.

**Owner test round after M4 (needs a test group, about 15 minutes):** follow `docs/05-test-groups.md`, parts A to G. The checks that only a live Telegram can answer: the selective reply field really opens only for the person being set up; the bot greets when added; the mention notifies the person on duty; the copy link opens Telegram's group picker.

### 11.12 M5 task list (Hamburg, Braunschweig, several services)

Decided while planning M5 (2026-12-14):
- **Three new adapters**, each in its own package with offline fixtures in `testdata/`, a `live` test and the shared politeness rules (§3.5): `internal/provider/srh` (Hamburg), `internal/provider/alba` (ALBA Braunschweig, ID `alba_bs`), `internal/provider/cederbaum` (ID `cederbaum_bs`, implements `provider.BulkFetcher`).
- **Address keys:** `srh:<hnId>`; `alba_bs:<street>|<hausnr><zusatz>` (ALBA has no IDs, lower-case, trimmed); `cederbaum_bs:<street label as on the page>` (the label, never the index).
- **Coverage:** add the areas `hamburg` (key `02000000`) and `braunschweig` (key `03101000`) to `coverage.toml`; `make coverage-data` extends the street index and `zips.gen.toml`. Braunschweig's paper bin has two options (ALBA, Cederbaum) → the service choice. Everything else has one option.
- **Service choice in the wizard** (new step after the bins, only for bins with several options): `[ALBA] [Cederbaum] [Beide] [🤷 Weiß nicht]`. "Beide" keeps both sources for that bin. "Weiß nicht" asks all options for the confirmed address: one finds dates → that one is used and the bot says so; several do → the dates are shown side by side and the user is asked once more `[ALBA] [Cederbaum] [Beide] [Weiß immer noch nicht]`; "still don't know" keeps all and sets `chat_sources.unsure = 1`. A service the user *chose* that can't find the address shows its own street list; a service that only came from "Weiß nicht" is silently dropped.
- **Merged lines:** the same bin on the same day from two sources is one line naming both operators ("🔵 Papier (ALBA + Cederbaum)"), counted once; for `unsure` sources reminders name the operator. The bins screen shows "❓ Papier: Entsorger unklar" until settled; "🗑️ Tonnen" can settle it.
- **Refresher:** bulk providers get one schedule for the whole provider (`provider_state.next_refresh_at`, once a day at a random time in 01:00–05:00); their addresses get `refresh_reason = 'bulk'` and no times of their own. ALBA is a block provider with a 240 s background gap (already in the refresher's tables), Hamburg a rolling one (5 s).
- **Nightly live tests** for every provider incl. the coverage check of §3.8 (aha's ICS still contains "Leichtverpackungen" for a Umland address); a failing live test turns the nightly CI job red.

Parts:
1. Provider interface: `BulkFetcher` (done), adapters `srh`, `alba`, `cederbaum` with fixtures and tests (parallel helpers).
2. Coverage: new areas, `make coverage-data` (street index + PLZ), coverage tests still pass (every area has residual, paper, packaging).
3. Wizard: service choice step, "Weiß nicht" flow, per-source resolve with silent drop, `chat_sources.unsure`.
4. Merged lines and operator names in reminders, `/next`, `/week`, dates; bins screen with the "unklar" hint.
5. Refresher: bulk providers; main wiring of the new providers (the interactive limiter of 1 request/s per provider).
6. Nightly live tests and CI job; `docs/` update (guide for the owner is not needed: nothing new to click).
7. Tests: scripted wizard scenarios (Hamburg, Braunschweig with each choice), refresher bulk scenario, merged lines, golden screens.

**Done when:** `make test` and `make lint` pass; scripted wizards complete for a Hamburg and a Braunschweig address (with the paper bin from ALBA, from Cederbaum, from both, and via "Weiß nicht"); a bulk refresh updates all Cederbaum addresses with one request; merged lines are tested; the image builds. A live check of the new cities belongs in the next owner round (any address in Hamburg or Braunschweig works; a public one is fine).

### 11.13 M5 result and notes (2026-12-14)

**What was built:** adapters `srh` (Hamburg), `alba` (ALBA Braunschweig) and `cederbaum` (bulk), the areas `hamburg` and `braunschweig` (street index now 24,841 streets in 23 areas), the service question and "Weiß nicht" flow in the wizard (`internal/bot/service.go`), operator names in reminders and lists, the "Entsorger unklar" hint on the bins screen, bulk refreshing (`internal/refresher/bulk.go`), the nightly live-test workflow (`.github/workflows/live.yml`), and scripted wizard tests (`internal/bot/service_test.go`).

**Facts the adapters found (differences from the plan):**
- **Hamburg:** `Rathausmarkt 1` is not in SRH's list; test data uses Rathausmarkt 5. The street search returns no district or postcode. SRH marks no holiday shifts (there are simply no events on Christmas Day etc.), so `Shifted` is always false. `hnIds=1` is a REAL private address: never use small numbers in tests. Batching several hnIds in one request works but events carry no hnId, so it is not used.
- **ALBA:** already serves next year's calendar in December, so the "wait for the probe" state will rarely occur for it. A December fetch costs 2 requests (this year and next). The search is spelled by ALBA (`Str.`/`Straße` variants are tried). The ICS has no shift marker. ALBA's robots.txt asks for 240 s between requests, so its live test sets `MinInterval` to 240 s and runs only weekly (Sundays) in CI.
- **Cederbaum:** one page of 415 KB with 1,820 street sections (1,814 distinct labels) and the dates for Oct 2026 to Jan 2027 (88 days). Holiday shifts are already inside the dates; `Shifted` is derived from weekday changes (best effort). The page is cached 24 h; `FetchAll` always downloads fresh. House-number ranges such as `Adolfstr. 31-42` are resolved by the adapter.

**Refresher, bulk providers:** `Refresher` treats a provider that implements `BulkFetcher` as bulk: one `FetchAll` per day at a random time in 01:00–05:00 (the first one at once), every followed address is updated from that one response, their `refresh_reason` is `bulk` and `next_refresh_at` is NULL. A download failure retries after 1 h, 4 h, …, three in a row pause the provider for 6 hours. A street that vanished from the page only fails its own schedule (no circuit breaker). `provider_state.next_refresh_at` holds the provider's next fetch.

**Service choice:** details are in §3.6 and §11.12. One bug found by the scripted tests: the empty `Svc` map disappears when the wizard session is stored as JSON, so it is nil after loading (fixed in `onServiceChoice`).

**Live check for the next owner round** (nothing else about M5 can be tested offline): set up a Hamburg address (any public one, e.g. Rathausmarkt 5, 20095) and a Braunschweig address (e.g. Altstadtmarkt 7, 38100) with the test bot, once with "ALBA", once with "Weiß nicht".

### 11.14 M6 task list (full status web interface)

Decided while planning M6 (2026-12-14):
- **One snapshot, built at most once a minute.** All numbers of §8.1 come from `store.Dashboard` (plain SQL, no new tables) plus a few in-memory values (send queue, uptime). The result is cached for 60 s, so reloading the page or a monitoring tool polling `/api/status.json` never causes more than one round of queries a minute.
- **Left out on purpose (not worth the code yet):** the "p95 delay against the planned slot" and "busiest minute" of §8.1 (the share of reminders sent outside their window, the number that matters, is shown); a per-operator count for services other than the Remondis yellow bin (the per-service table shows chats per data source plus the Remondis line). Both can be added later without a schema change.
- **New counters** in `stats_daily`: `street_exact`, `street_suggest`, `street_none`, `street_provider` (street input, counts only). Nothing typed is stored.
- **Charts** are inline SVG written by a small Go function (bars with a title tooltip), no JavaScript.
- **City requests** get their own page `/requests` with status buttons (plain HTML forms, POST accepted only if `Origin` matches `Host`).
- **Privacy:** the page and the JSON contain only totals, area names, provider names and raw waste labels from the cities' own websites. A test fills the database with recognisable fake data and checks that none of it appears in any page.

Parts:
1. Store: `Dashboard` queries (chats, by area, by service, activity, charts, provider rows with planned fetches, coverage gaps, unknown labels, table sizes), `StatSeries`, `SetCityRequestStatus`.
2. Counters: street input; sender queue depth.
3. Web: `/` dashboard sections and SVG charts, `/requests`, `/api/status.json`, CSRF check, health lights per provider.
4. Tests: queries with seeded data (fake clock), page golden-ish checks (every section present), CSRF, privacy test, `EXPLAIN QUERY PLAN` for the queries that scan pickups.
5. Docs: README mention; `docs/` guide for the owner is not needed (the page is already reachable at the same port).

**Done when:** `make test` and `make lint` pass; the dashboard renders every section of §8.1 (with seeded data in a test); `/requests` changes a status; `/api/status.json` returns the same data; no personal data on any page (test); the image builds.

### 11.15 M6 result and notes (2026-12-14)

**What was built:** the full dashboard on `/` (checks, users incl. paused and new 7/30 days, by city, by service incl. the Remondis line, "Weiß nicht" count, data coverage with the §3.8 check as a traffic light, unknown waste labels, activity today/7 days, done rate, rotation, street-input counters, three SVG charts, system lines, one card per data source with its planned fetches for the next 14 days), `/requests` with status buttons, `/api/status.json`. Code: `internal/store/dashboard.go`, `internal/web/{snapshot.go,svg.go,requests.go,templates/}`.

**Choices and differences from §8.1:**
- The numbers are cached for 60 s (one round of queries a minute at most). With 10,000 seeded chats the queries take about 0.2 s (test `TestDashboardStaysFastWith10000Chats`).
- Not built (noted in §11.14): p95 delay against the planned slot and busiest minute. The share of reminders outside their window is shown instead (yellow above 0, red above 1 %).
- Per-operator counts exist only for the Remondis yellow bin (chats that want that bin in Remondis towns); other services are counted per data source.
- **CSRF:** the status buttons are accepted only with an `Origin` header that equals `Host`; no header means refused. The Content-Security-Policy now allows forms to `'self'`.
- **Coverage check (§3.8)** on the page: red if a schedule followed in a Remondis town has no yellow-bin dates. The live check against aha's real calendar is the nightly CI test.
- A traffic light per data source: yellow after a failed attempt, red after three failures in a row or while paused. The age of the last success is shown but does not colour the light (fetches can be days apart by design).
- Test `TestNoPersonalDataOnAnyPage` seeds recognisable fake chat IDs, addresses, names and postcodes and checks that none appears on `/`, `/requests`, `/api/status.json` or `/healthz`.
- New counters: `street_exact`, `street_suggest`, `street_none`, `street_provider`. `Sender.QueueDepth()` feeds the queue line.

**For the owner (nothing to click):** open `http://<truenas-ip>:8095` after the next update. `docker-compose.yml` is unchanged.

### 11.16 M7 task list (public launch)

Decided while planning M7 (2026-12-14):
- **`/privacy` (`/datenschutz`) and `/delete` (`/loeschen`)**, both reachable by buttons: Help → 🔒 Datenschutz, Settings → 🗑️ Meine Daten löschen. Deleting asks once ("Ja, alles löschen"), removes the chat and everything that belongs to it (cascade, incl. its city requests), marks schedules nobody follows any more as unused, and says so. In groups only admins may delete.
- **Abuse limits (§8.3)** in memory per chat (reset on restart is fine): 5 completed setups per day, 30 typed addresses per hour, 20 provider lookups per hour; city requests were limited to 3 per day already. A hit shows "Bitte versuch es später noch einmal."
- **Admin alerts (§8.4)** with `ADMIN_CHAT_IDS`: provider paused after 3 failures, unknown waste label (once per label and process), panic in a background loop. At most one identical alert per hour. No personal data in alert texts.
- **Supergroup migration:** on `migrate_to_chat_id` all settings, reminders, rotation, notices and city requests move from the old chat ID to the new one in one transaction (an unconfigured placeholder for the new ID is replaced; a configured one is never overwritten).
- **Rotation size:** at most 50 people per group.
- **Group privacy sentence:** the address question in groups says that everyone in the group can read what is typed.
- **Launch material:** README for the public repo-reader, `docs/06-launch.md` (final BotFather profile: name, about text, picture, commands, privacy), `docs/07-live-test.md` (the ONE batched test round for M3 to M7).

Parts: 1 store (`DeleteChat`, `MigrateChat`, rotation cap); 2 privacy/delete screens, commands, buttons; 3 limits; 4 alerts; 5 migration handler; 6 texts (privacy, group sentence); 7 docs; 8 tests incl. the reachability test for the two new commands.

**Done when:** `make test` and `make lint` pass; the new commands are reachable by buttons (test); deleting a chat leaves no row that belongs to it (test over every table); migration keeps everything (test); limits and alerts are tested with a fake clock; the image builds. The live test round (`docs/07-live-test.md`) is then the one thing the owner has to do.

### 11.17 M7 result and notes (2026-12-14)

**What was built:** `/privacy` (`/datenschutz`) and `/delete` (`/loeschen`) with buttons (Help → Datenschutz, Settings → Datenschutz / Meine Daten löschen, privacy screen → delete) and one confirmation; in groups delete is admin-only, privacy is for everybody. `store.DeleteChat` removes the chat and everything that belongs to it and marks schedules nobody follows any more as unused. In-memory limits per chat (`internal/bot/limits.go`): 5 finished setups per day, 30 typed addresses per hour, 20 provider lookups per hour (a hit shows "Bitte versuch es später noch einmal"). Alerts to `ADMIN_CHAT_IDS` (`internal/alert`, one identical text per hour) for a provider that was paused after three failures, an unknown waste label (once per label and process) and a panic in a background loop. Supergroup migration (`store.MigrateChat`, `internal/bot/migrate.go`). Rotation cap of 50 people. A privacy sentence on the address question in groups. Docs: `docs/06-launch.md`, `docs/07-live-test.md`, README, ADMIN_CHAT_IDS explained in `docs/03`.

**Choices and differences from the plan:**
- The limits are kept in memory, so a restart gives everybody a fresh start. For a hobby bot that is enough; the numbers are the ones of §8.3. They are checked in `internal/bot/privacy_test.go` with small values.
- Alerts carry no chat IDs, addresses or names: only provider names (public) and the raw waste label from a city's website.
- `docker-compose.yml` did not change (`ADMIN_CHAT_IDS: ""` was already there). The owner enters the ID in the Portainer editor only.
- Delete in a group deletes the whole group's settings; the private chat the settings were copied from is not touched (test).
- No data migration of the database was needed in any milestone; the schema is still the one of §5.3.

**Verified automatically:** `make test`, `make lint`, the race detector on bot, store (without the 10,000-chat speed tests, which are slower than their limit under the detector by design), refresher, alert and cmd; the image builds (19.6 MB) and starts with a fake token and `ADMIN_CHAT_IDS`; the token never appears in the logs.

**Not verified (needs the real services):** everything in `docs/07-live-test.md`: reminders, follow-ups and groups on real Telegram, Hamburg and Braunschweig on the real websites, the status page in a browser, the real Portainer and TrueNAS setup, and the GitHub image pull.

## 12. Open questions

1. Confirm the bot's exact username (presumably `@TonnenTickerBot`).
2. (done in M7) **Supergroup migration.** When a group becomes a supergroup, Telegram sends a service message with `migrate_to_chat_id` and the group gets a *new* chat ID. M7 moves everything from the old ID to the new one (`store.MigrateChat`, handler in `internal/bot/migrate.go`).
3. (done in M1) Before M1: save real aha responses (HTML and ICS for one test address) as fixtures. The owner can supply their own address for live testing. **Never commit their real address.** Use a public address, e.g. a town hall, for the fixtures.
