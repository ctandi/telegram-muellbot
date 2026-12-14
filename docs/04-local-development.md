# 4. Working on the bot on your own computer

You don't need to install Go. Every command runs inside a Docker container that has the right Go version. All you need is **Docker**, **make** and **git**, which are already installed on your machine.

All commands are typed into a terminal **inside the project folder** (`telegram-muellbot`).

## One-time setup

1. Create your **test bot** with BotFather and copy its token ([01-botfather.md](01-botfather.md), part C).
2. Copy the settings template:
   ```
   cp .env.example .env
   ```
3. Open `.env` in a text editor and paste your **test** token after `TELEGRAM_TOKEN=`. Save.

   > `.env` is listed in `.gitignore`, so git never picks it up. Still: never put the **live** token in it, and never paste its content anywhere.

## Everyday commands

| Command | What it does |
|---|---|
| `make test` | Runs all automatic tests. They need no internet and no token. **Run this before every commit.** |
| `make lint` | Checks that the code is formatted properly and passes Go's built-in checks. |
| `make fmt` | Formats the code automatically (fixes what `make lint` complains about). |
| `make build` | Builds the program into `bin/muellbot`. |
| `make run` | Starts the bot with your `.env` settings. Stop it with `Ctrl+C`. |
| `make docker` | Builds the same Docker image that GitHub builds, and prints its size. |
| `make golden` | Only after you changed a bot screen on purpose: updates the saved reference output of the screen tests. Check the change in git before committing it. |
| `make help` | Lists these commands. |

The first run of any command downloads Go and libraries, which takes a minute. Later runs are fast.

## Try the bot

1. `make run`
2. Wait for a log line saying `connected to Telegram`.
3. In Telegram, open your **test** bot and send `/start`. You should get the greeting and a language button.
4. Open the status page in your browser: <http://localhost:8095>. It should say **Alles in Ordnung**.
5. Stop the bot with `Ctrl+C`.

Your test data lives in the folder `data/` (not in git). To start from scratch, delete that folder.

### Alternative: the test compose file (runs the real Docker image)

`make run` runs the bot straight from the source. If you'd rather test the **finished image**, exactly as it will run on the NAS (same user, same health check), use the test compose file:

1. Open `docker-compose.test.yml` and replace `PASTE-YOUR-TEST-BOT-TOKEN-HERE` with the token of your **test** bot. The file is listed in `.gitignore`, so git never uploads it.
2. `docker compose -f docker-compose.test.yml up --build`
3. Use the bot and the status page (<http://localhost:8095>) as above. Stop it with `Ctrl+C`.
4. To delete the test database as well: `docker compose -f docker-compose.test.yml down -v`

If you don't have the file (it isn't in the repository), copy `docker-compose.yml`, add a `build: .` line under the service and replace the token.

## What "the tests" are

The folder of each part of the program contains files ending in `_test.go`. They check behaviour without a real Telegram:

- a **fake Telegram server** plays the role of Telegram, so `/start`, the language button, and the command menu can be tested in a second;
- a real temporary database is created for each test and thrown away afterwards;
- screen tests compare each bot message with a saved reference (the "golden files" in `testdata/`).

If a test fails, the message says which expectation was broken. If you changed something on purpose, update the expectation; if not, you've found a bug.

## Before you commit

```
make lint
make test
```

Both must finish without errors. The same two checks run on GitHub after you push, and the Docker image is only built if they pass.

## Refreshing the built-in data (rarely needed)

- `make coverage-data` downloads the public street list (OpenStreetMap, via OpenPLZ, about 55 MB, saved in `.cache/`) and rebuilds the small files the bot carries inside: the street index and the list of postal codes. Do this every few months, or when a city is added. Then run `make test` and commit the changed files.
- `make fixtures` re-records the saved pages of the aha website that the tests use (about 10 requests, one per second). Do this when the tests say aha changed its page.

## Trying the bot with lots of fake users

To see how the bot and the status page behave with many chats, fill the **test database** with fake ones (they can never be real people, and the bot never writes to them):

```bash
docker compose -f docker-compose.test.yml run --rm muellbot seed --chats 10000
docker compose -f docker-compose.test.yml run --rm muellbot seed --clean     # removes them again
```

Never run this against the live database on the NAS.
