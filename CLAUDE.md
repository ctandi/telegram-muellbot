# Tonnen-Ticker (telegram-muellbot)

A public Telegram bot that sends trash pickup reminders. It's written in Go, deployed to TrueNAS with Portainer, and gets its pickup dates from one adapter per city (Hannover first).

**Read [PLAN.md](PLAN.md) before doing anything.** It holds every decision, the provider research, the data model, and the milestone task lists (§9 and §11.3).

## Working rules
- Work one milestone at a time (M0, M1, …). Each milestone must be deployable on its own.
  - In PLAN.md §9, set its status to "🔄 in progress" at the start and "✅ done" at the end.
  - Only M0 has a detailed task list (§11.3). **For M1 and later, first write the milestone's task list into PLAN.md §11** (same style as §11.3, with a "Done when" check). The owner decided on 2026-12-14 that no separate OK is needed: write the list, then start.
  - If something in the plan turns out to be wrong or impossible, say so and propose a fix in PLAN.md. Don't quietly do something else.
- The owner wants **few manual tests**. Build as much as possible, and run all automated tests yourself (fake Telegram server, offline fixtures, the Docker image). Ask the owner to try something live (real bot, real Portainer) only when it can't be checked any other way, and then batch everything into one test round, with exact steps. Don't stop after each milestone to wait for a manual test.
- Go isn't installed locally. Run Go only through the Makefile, which uses the `golang:1.27-alpine` Docker image.
- Before you use a library's API, read its source or godoc from the module cache. Don't write calls from memory.
- The owner is not a professional programmer:
  - Explain changes in plain language.
  - Comments say *why*.
  - Every manual step (BotFather, TrueNAS, Portainer, GitHub tokens) gets a click-by-click guide in `docs/`.
- Never commit secrets (bot token, `.env`) or the owner's real address. Fixtures use public addresses.
- Commit and push only when the owner asks.
- Provider adapters need offline fixture tests in `testdata/`. Live tests sit behind the `live` build tag.
- Bot UX follows PLAN.md §4.1:
  - Inline keyboards and one edited message per flow.
  - Screens are pure render functions with golden tests.
  - Callback data stays under 64 bytes, with long values in `wizard_sessions`.
  - In groups, text input uses selective ForceReply.
  - Every command is also reachable by buttons from the home menu, and has a German name (`cmdname_<key>` in the texts). Add each new command to `TestEveryCommandIsReachableFromTheMenu`.
- Database rules (PLAN.md §5):
  - All SQL lives in `internal/store`.
  - The schema follows §5.3 exactly.
  - One writer connection, and no transaction is held during network calls.
  - Every hot query has an `EXPLAIN QUERY PLAN` test.
- Street input (§3.9):
  - Match only against the embedded offline street index.
  - Never send what the user typed to a third party. City websites only get the confirmed street.
  - Keep the OpenStreetMap/ODbL attribution.
- The status web interface (§8.1) has no login, so it shows only totals. Never put addresses, names, usernames or chat IDs on it.
- Logs: never log an address, a name, a username or typed text. Chat IDs are allowed only at DEBUG level, because WARN/ERROR lines appear on the status page (§8.2).
