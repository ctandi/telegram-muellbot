-- Initial schema. Copied from PLAN.md §5.3: keep the two in sync.
-- (Later changes go into new numbered files, never into this one.)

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
