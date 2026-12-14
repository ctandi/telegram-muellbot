# 5. Trying the bot in a group (test round for M4)

This guide shows how to try the group features with your **test bot** (never the live bot). It takes about 15 minutes. A second person is helpful for two of the checks, but not required: any family member, or a second Telegram account of yours, will do.

## Before you start

1. Your test bot runs on your computer (`docker compose -f docker-compose.test.yml up --build`, see [04-local-development.md](04-local-development.md)).
2. Check the test bot's group settings in BotFather: `/mybots` → your **test bot** → **Bot Settings**.
   - **Allow Groups?** must be **Enabled**.
   - **Group Privacy** stays **Enabled** (the default). The bot then sees only commands and replies to its own messages, which is all it needs.

## A. Create a test group and add the bot

1. In Telegram: **New Group**. Add yourself (and, if you have one, the second person). Name it e.g. `Tonnen-Test`.
2. Open the group → tap the group name at the top → **Add member** → search for your test bot's `@username` → add it.
3. **Expected:** the bot posts a greeting with a button **📍 Adresse einrichten**.

## B. Set up the group (admin only)

You created the group, so you are its admin.

1. Tap **📍 Adresse einrichten**. The bot asks for your postcode and shows a reply field.
2. **Answer by replying to the bot's message** (the reply field opens by itself for you; otherwise swipe the bot's message to the left or tap *Reply*). A normal message that is not a reply is ignored on purpose, so a chat about something else never gets mixed up with the setup.
3. Go through the same steps as in your private chat: bins, street and house number (use a public address, e.g. `Trammplatz 2` in 30159 Hannover, not your own), confirm, choose a reminder window.
4. **Expected at the end:** a "Fertig" message with the button **🙋 Ich bin dabei**.

> **Privacy note for the group:** what you type (the address!) stays visible to everybody in the group, because the bot can only tidy it away if it is a group admin with the right to delete messages. If you want that: group info → **Administrators** → **Add Administrator** → your test bot → switch on **Delete messages** only. Otherwise use `Trammplatz 2` here, which is a public address anyway.

## C. Only admins can change things (needs a second person)

1. The second person, who is **not** an admin, taps **⏸️ Pause** (or **⚙️ Einstellungen**) in the group menu (`/menue`).
2. **Expected:** a short pop-up "Nur Admins können das ändern", and nothing changes.
3. The same person types `/erinnerungen`. **Expected:** the answer "Das können nur Admins dieser Gruppe."
4. They can still open **📅 Termine**, **❓ Hilfe**, and use **✅ Rausgestellt** on reminders.
5. Optional: with the group's admin list open, make the second person an admin. Their buttons work right away.

## D. Duty rotation

1. Everybody who wants to take part taps **🙋 Ich bin dabei** (or types `/dabei`). Try it with two or three people if you can.
2. Type `/rotation`. **Expected:** the list with numbers, and an arrow behind the person who is up at the next pickup ("← dran am Di, 15.12.").
3. As admin, tap **↕️ Reihenfolge**, pick a person, and move them up or down. Tap **✅ Fertig**.
4. As admin, tap **⏭️ Weiterschieben**: the arrow moves to the next person.
5. Tap **🚪 Ich steige aus** as a member: they disappear from the list.

## E. A reminder with the person on duty

1. As admin: `/erinnerungen` → add a reminder **"Am Vortag"** in the window of the current hour (it needs a pickup tomorrow; check `/naechste`). If there is already one, that is fine.
2. Wait for the reminder (up to an hour; the bot sends at a fixed minute in the window).
3. **Expected:** the usual reminder with the buttons, and a last line **👤 Dran ist: Name**. The name is a link, and that person gets a notification.
4. Press **✅ Rausgestellt**. **Expected:** the message turns into "✅ Erledigt von <your name> um …".

## F. Copy your private settings into a group

1. Use a **second** test group (or remove the settings first with a fresh group).
2. In the **private chat** with the test bot: `/einstellungen` → **👥 Auch in einer Gruppe nutzen** → **👥 Gruppe auswählen**.
3. Telegram shows your groups. Choose the second group and confirm. (If the bot is not in it yet, Telegram adds it.)
4. **Expected:** in that group the bot says "Ich habe deine Einstellungen … übernommen" with the address.
5. Tap the same link again. **Expected:** "Dieser Link ist abgelaufen oder wurde schon benutzt."

## G. Removing the bot

1. Remove the test bot from the second group (group info → the bot → **Remove**).
2. **Expected:** nothing visible in the group. In the bot's logs there is no error, and reminders for that group stop. If you add the bot again later, it shows the menu (the settings are kept).

## Known limits (on purpose, for now)

- Admins who write **anonymously** ("as the group") can use buttons, but cannot answer the setup questions by reply, because Telegram then does not say who they are. Write as yourself for the setup.
- If a group turns into a **supergroup** (Telegram does that when the group grows or gets certain features), Telegram gives it a new ID and the bot treats it as a new group: run the setup again, or use the copy link. This is planned for the public launch (M7).
