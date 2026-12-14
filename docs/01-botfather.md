# 1. BotFather: token and bot settings

**BotFather** is Telegram's own bot for creating and managing bots. You use it to get the **token**: a long secret text that proves "this program is Tonnen-Ticker".

> ⚠️ **The token is a password.** Anyone who has it can control your bot. Never post it in a chat, never commit it to GitHub, never include it in a screenshot. The only places it belongs: the **Portainer** stack settings (live bot) and your local **`.env`** file (test bot).

BotFather's menus change slightly from time to time. If a button has a slightly different name, look for the closest one.

## A. Get the token of the live bot (Tonnen-Ticker)

1. Open Telegram and start a chat with **@BotFather** (it has a blue check mark).
2. Send `/mybots`.
3. Tap **Tonnen-Ticker**.
4. Tap **API Token**.
5. BotFather shows the token. It looks like `123456789:AAH...` (digits, a colon, then a long mix of letters and digits).
6. Copy it and paste it straight into Portainer (see [03-portainer-stack.md](03-portainer-stack.md)). Don't save it anywhere else.

## B. If the token leaks

If you pasted it somewhere by mistake, or someone else may have seen it:

1. `/mybots` → **Tonnen-Ticker** → **API Token** → **Revoke current token**.
2. BotFather shows a **new** token and the old one stops working immediately.
3. Enter the new token in Portainer (stack → **Editor** → the `TELEGRAM_TOKEN` line) and redeploy the stack.

## C. Create a separate TEST bot (do this once)

While the program is being built, you test on your own computer. Do **not** use the live token for that, otherwise your test program and the real bot would fight over the same messages.

1. In the chat with @BotFather send `/newbot`.
2. **Name:** anything, e.g. `Tonnen-Ticker Test`.
3. **Username:** must end in `bot` and be unique, e.g. `TonnenTickerTestBot`. (If it's taken, try another.)
4. BotFather replies with the **test token**. Put it into your local `.env` file (see [04-local-development.md](04-local-development.md)).

## D. Settings for the live bot

`/mybots` → **Tonnen-Ticker** → **Bot Settings**:

| Setting | What to choose | Why |
|---|---|---|
| **Group Privacy** | **Enabled** (this is the default) | The bot only sees commands and replies addressed to it, not every message in a group. That's all it needs, and it's better for privacy. |
| **Allow Groups?** | **Enabled** | Otherwise nobody can add the bot to a family group. |

You do **not** need to set the list of commands (`/start`, `/help`, …). The program registers its own command menu in German and English every time it starts.

## E. Optional: profile picture

`/mybots` → **Tonnen-Ticker** → **Edit Bot** → **Edit Botpic**, then send a square picture (at least 512 × 512 pixels works well).

The bot's description text (shown before someone presses Start) is also set by the program itself, in German and English.
