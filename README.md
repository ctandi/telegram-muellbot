# Tonnen-Ticker

A public Telegram bot that reminds people (and groups) to take out their trash. It looks up the official pickup dates for your address and messages you at a time you choose, in German or English.

> **Status:** feature-complete, in the final live test. Milestones **M0** (skeleton), **M1** (address setup for Hannover and Region Hannover, menu, pickup dates, city requests) **M2** (reminders in time windows, pause, settings, planned refresh of pickup dates, nightly backup) **M3** ("Rausgestellt" button, snooze, follow-up reminders) **M4** (groups with admin-only settings, duty rotation, copying settings from a private chat into a group) **M5** (Hamburg, Braunschweig, choosing between several waste services) and **M6** (the full status web page with city requests and JSON) and **M7** (privacy text, delete command, limits against misuse, alerts to the owner, group moves to a supergroup) are built. The full plan is in [PLAN.md](PLAN.md).

## What it does

- Reminders **in time windows** ("the day before, between 3 and 4 pm"), several per chat
- A **"Rausgestellt ✅"** button, with follow-up reminders until somebody presses it
- **Duty rotation** in groups
- Pickup dates from the waste companies: **Hannover/Region Hannover (aha)**, **Hamburg** (Stadtreinigung) and **Braunschweig** (ALBA, Cederbaum)
- Spelling-tolerant street input ("Did you mean …?")
- A **status page** for the home network: number of users, cities, and whether everything works

## How it is built

- **Go**, one static program, running as a Docker container on TrueNAS (deployed with Portainer)
- **SQLite** database in a single file (plenty for tens of thousands of chats)
- Receives Telegram messages by **long polling**: no open port, no certificate needed
- Each city has its own **provider** (adapter) for its waste company
- A GitHub Action tests every change and builds the image; Portainer pulls it

Details, decisions and the database design are in [PLAN.md](PLAN.md).

## Guides

| | |
|---|---|
| [docs/01-botfather.md](docs/01-botfather.md) | Get the bot token, test bot, bot settings |
| [docs/02-truenas-dataset.md](docs/02-truenas-dataset.md) | Create the dataset for the database on TrueNAS |
| [docs/03-portainer-stack.md](docs/03-portainer-stack.md) | Run the bot with Portainer, GitHub image token, updating |
| [docs/04-local-development.md](docs/04-local-development.md) | Work on the bot on your own computer |
| [docs/05-test-groups.md](docs/05-test-groups.md) | Try the group features with a test bot |
| [docs/06-launch.md](docs/06-launch.md) | Bot profile, privacy settings, alerts, what to watch after launch |
| [docs/07-live-test.md](docs/07-live-test.md) | The one live test round before launch |

Quick start for development: `cp .env.example .env`, put your **test** bot token in it, then `make test` and `make run`.

## Privacy

Addresses are personal data. The bot stores only what it needs, never logs addresses, names or typed text, and `/delete` (`/loeschen`) erases everything about a chat at any time. `/privacy` (`/datenschutz`) tells users exactly what is stored. Chats that block the bot are erased after about six months. Per chat there are limits against misuse (setups, typed addresses, requests to a city website). The status page shows totals only. Street input is checked on the bot's own server and never sent to a third party.

## Credits

- The research on how the waste companies publish their dates builds on the MIT-licensed [hacs_waste_collection_schedule](https://github.com/mampfes/hacs_waste_collection_schedule). This project is an independent implementation.
- Street data: © OpenStreetMap contributors, [ODbL](https://opendatacommons.org/licenses/odbl/), via [OpenPLZ](https://github.com/openpotato/openplzapi.data).
