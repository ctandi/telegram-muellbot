# Tonnen-Ticker: Telegram bot for trash pickup reminders (Müllabfuhr-Erinnerung)

**[👉 Open the bot in Telegram: @TonnenTickerBot](https://t.me/TonnenTickerBot)** · free · German and English · no sign-up

Tonnen-Ticker is a free Telegram bot that reminds you (or your family group) in time which bin has to go to the curb: **Restmüll, Biotonne, Papiertonne, Gelbe Tonne / Gelber Sack**. It looks up the official collection dates for your address and messages you in a one-hour window you choose, for example "the evening before, between 6 and 7 pm".

**Deutsch:** Der Tonnen-Ticker ist ein kostenloser Telegram-Bot, der dich rechtzeitig an die **Müllabfuhr** erinnert: Restmüll, Biotonne, Papiertonne und Gelbe Tonne. Er kennt die Abfuhrtermine (Abfuhrkalender) für **Hannover und die Region Hannover (aha)**, **Hamburg (Stadtreinigung)** und **Braunschweig (ALBA, Cederbaum)**. Du gibst nur Straße und Hausnummer ein, den Rest erledigen Tasten im Chat. Auch für Familien- und WG-Gruppen mit wechselndem Tonnendienst. Starten: [t.me/TonnenTickerBot](https://t.me/TonnenTickerBot).

## Supported cities

| City / area | Waste service |
|---|---|
| Hannover and 20 towns in the Region Hannover | aha, Remondis (yellow bin) |
| Hamburg | Stadtreinigung Hamburg |
| Braunschweig | ALBA, Cederbaum |

Your city is missing? Tap **"Meine Stadt fehlt" / "Request my city"** in the bot. Requests decide what is built next.

## What it does

- Reminders **in time windows** ("the day before, between 3 and 4 pm"), several per chat
- A **"Rausgestellt ✅"** button, with follow-up reminders until somebody presses it
- **Duty rotation** in groups
- Pickup dates from the waste companies: **Hannover/Region Hannover (aha)**, **Hamburg** (Stadtreinigung) and **Braunschweig** (ALBA, Cederbaum)
- Spelling-tolerant street input ("Did you mean …?")
- A **status page** for the home network: number of users, cities, and whether everything works

## How it is built (and how to host your own)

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

## License

This project (code, texts and docs) is licensed under **[Creative Commons Attribution-NonCommercial-ShareAlike 4.0 International (CC BY-NC-SA 4.0)](LICENSE)**. In plain words:

- ✅ You may use it, run your own copy, study it and change it **for non-commercial purposes** (private use, families, neighbourhoods, clubs, schools, hobby projects).
- ✅ If you share your changed version, you must **publish it under the same license** and say where it comes from (credit: [ctandi/telegram-muellbot](https://github.com/ctandi/telegram-muellbot)).
- ❌ You may **not** use it commercially (selling it, offering it as a paid service, using it in a business product) without asking first.

This is a source-available license, not an "open source" license in the strict sense, because of the non-commercial part. The street data in `internal/streets/data/` is not covered by it: it comes from OpenStreetMap and stays under its own license (see Credits).

## Credits

- The research on how the waste companies publish their dates builds on the MIT-licensed [hacs_waste_collection_schedule](https://github.com/mampfes/hacs_waste_collection_schedule). This project is an independent implementation.
- Street data: © OpenStreetMap contributors, [ODbL](https://opendatacommons.org/licenses/odbl/), via [OpenPLZ](https://github.com/openpotato/openplzapi.data).
