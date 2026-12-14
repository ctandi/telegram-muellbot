# 6. Launch: the bot's public profile and alerts

Do this **once**, when you are happy with the live test round ([07-live-test.md](07-live-test.md)) and want other people to find the bot. Everything here is done in Telegram's **@BotFather**, except the alerts, which are one line in Portainer.

BotFather's menus change a little from time to time. If a button has a slightly different name, look for the closest one.

## A. The profile (what people see before they press "Start")

The program already sets the **description** and the **short description** itself, in German and English, every time it starts. You only need the name, the picture and the privacy settings.

1. Open **@BotFather** → `/mybots` → **Tonnen-Ticker** → **Edit Bot**.
2. **Edit Name:** `Tonnen-Ticker`.
3. **Edit Botpic:** a square picture, at least 512 × 512 pixels, for example a drawn trash bin. Use a picture you may use freely (your own drawing, or one from a free source with a licence that allows it).
4. Do **not** set a description or "About" text by hand, and do **not** set a command list by hand. The program sets them in both languages, and a hand-written one could hide the translations.

What people will see (set by the program):

| Language | Short description | Description |
|---|---|---|
| German | Erinnerungen an die Müllabfuhr | Ich erinnere dich rechtzeitig, wann welche Tonne an die Straße muss. Tippe auf „Start“, um deine Adresse einzurichten. |
| English | Bin collection reminders | I remind you in good time which bin has to go out to the street. Tap "Start" to set up your address. |

## B. Privacy and group settings

`/mybots` → **Tonnen-Ticker** → **Bot Settings**:

| Setting | What to choose | Why |
|---|---|---|
| **Group Privacy** | **Enabled** | The bot only sees commands and replies to its own messages in groups, never normal chat. |
| **Allow Groups?** | **Enabled** | Otherwise nobody can add it to a family group. |
| **Inline Mode** | **Off** (default) | The bot has no inline mode. |

## C. A link to share

The bot's link is `https://t.me/TonnenTickerBot` (if your username differs, use that one). Send it to friends or put it in a chat, a neighbourhood group or a notice board. Someone who opens it taps **Start** and is guided by buttons.

## D. Alerts to your own phone (optional but recommended)

With alerts the bot writes **you** a short message when something needs attention:

- a city's website failed three times in a row and the bot pauses it for 6 hours;
- a city shows a kind of waste the bot doesn't know yet;
- a background job crashed.

The same alert is sent at most once an hour, and it never contains an address, a name or a chat ID of another person.

1. In Telegram open a chat with **@userinfobot** and send `/start`. It answers with your **Id**, a number such as `123456789`. (This bot only sees your own ID.)
2. Open your live bot in Telegram and press **Start** once, otherwise the bot isn't allowed to write to you.
3. In **Portainer** → **Stacks** → your stack → **Editor**, change the line
   `ADMIN_CHAT_IDS: ""` to `ADMIN_CHAT_IDS: "123456789"` (your number). Several people: separate the numbers with commas.
4. Click **Update the stack**. Switch on **Re-pull image** only if you also want a new version.

## E. What to expect after the launch

- Check the **status page** (`http://<truenas-ip>:8095`) once a day at first. The most important lines are the traffic lights at the top and the "Städte" and "Heute" blocks.
- **City requests** from users show up on the page `/requests`. They are the list of what to build next.
- **Backups** are made every night in the `backups` folder inside your dataset (the last 7 are kept). A ZFS snapshot of the dataset is a good second layer.
- People can delete their data themselves with `/loeschen`. Data of chats that blocked the bot is deleted after about six months.
