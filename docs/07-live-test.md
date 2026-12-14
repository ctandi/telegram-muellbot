# 7. The live test round (one round for milestones M3 to M7)

Everything below was tested automatically with a fake Telegram and fake city websites. What nobody can test without the real thing is whether the **real Telegram** and the **real city websites** behave as expected. This is the one round that checks it. It takes about **45 minutes**, most of it waiting for one reminder, and you can do the parts in any order.

**Use your TEST bot, never the live one.** You need:
- the test stack on your computer: `docker compose -f docker-compose.test.yml up --build` (see [04-local-development.md](04-local-development.md)); leave it running;
- your **test bot** in Telegram, set up for an address of yours (it should have at least a yellow, residual and paper bin);
- optional but nice: a second person or a second Telegram account for the group checks;
- for part 6 only: the test bot's token and your chat ID in `docker-compose.test.yml`.

Write down anything that looks wrong (a screenshot is perfect) and send it to me. Everything that is fine needs no report beyond "all OK".

## 1. Rausgestellt, snooze and follow-ups (M3), about 40 minutes with waiting

1. In the test bot: `/einstellungen` → choose **30 Min** as the follow-up interval and **23:00** as the cut-off.
2. `/erinnerungen` → add a reminder **"Am Vortag"** in the window of the **current hour**. It needs a pickup tomorrow: check with `/naechste` first. If your next pickup is not tomorrow, set the reminder for the day before your next pickup instead.
3. Wait (up to an hour, the bot sends at a fixed minute inside the window). **Expected:** a reminder with two buttons, **✅ Rausgestellt** and **⏰ In 1 Std. nochmal**.
4. Do nothing for 30 minutes. **Expected:** a message "⏰ Nochmal zur Erinnerung …" arrives, and the buttons of the first message are gone.
5. Press **⏰ In 1 Std. nochmal** on the newest message. **Expected:** a small pop-up naming the time.
6. Press **✅ Rausgestellt**. **Expected:** the message turns into "✅ Erledigt um …" and no more follow-ups come.

## 2. Groups (M4), about 15 minutes

Follow [05-test-groups.md](05-test-groups.md) from A to G. The points only real Telegram can show: the reply field opens only for the admin who is setting up, the greeting when the bot is added, the notification for the person on duty, and the link that opens Telegram's group picker.

## 3. Hamburg and Braunschweig (M5), about 10 minutes

Use public addresses, not your own.

1. `/adresse` (or `/start` in a fresh chat) → postcode **20095** → bins → address **Rathausmarkt 5**. **Expected:** the confirm screen shows real pickup dates. Finish the setup.
2. `/adresse` again → postcode **38100** → bins. **Expected:** for the paper bin the bot asks **which service** (ALBA or Cederbaum) with a button "🤷 Weiß nicht".
3. Address **Altstadtmarkt 7**, choose **ALBA**. **Expected:** the confirm screen shows dates.
4. Repeat steps 2 and 3, but choose **🤷 Weiß nicht**. **Expected:** the bot checks both services and, if their dates differ, shows both and asks which one is right.
5. Finish with your own address again (`/adresse`), so your test chat is back to normal. If a limit message appears ("etwas oft"), wait an hour: you have used the daily setup limit of five.

## 4. The status page (M6), about 3 minutes

1. Open `http://localhost:8095` (on your computer) and scroll through it. **Expected:** green lights at the top, your test chats and their cities, "Heute" counters from the reminders you got, three small charts, one card per data source.
2. Open `/requests`. In the test bot press **🏙️ Meine Stadt fehlt** (in `/hilfe`) and request a made-up city, for example "Musterstadt". **Expected:** it shows up on `/requests`. Change its status with the buttons.
3. Open `http://localhost:8095/api/status.json`. **Expected:** the same numbers as text.
4. **Nothing on any of these pages may show your address, your name or a chat ID.** Tell me if it does.

## 5. Privacy, delete and limits (M7), about 5 minutes

1. `/datenschutz`. **Expected:** the privacy text with a button **🗑️ Meine Daten löschen**. Also open it through `/hilfe` → **🔒 Datenschutz** and through `/einstellungen`.
2. In a test group: `/datenschutz` as a member works; `/loeschen` as a member answers "nur Admins".
3. In the group, start the address setup as admin. **Expected:** the address screen has the note that everybody in the group can read what is typed.
4. **The delete flow** in a spare chat: set up the bot, then `/loeschen` → **Ja, alles löschen**. **Expected:** "Gelöscht …". Press `/start`: the bot starts from scratch, and the status page shows one chat less.
5. **Group becomes supergroup** (only if you want to try it): in a test group with settings, open group info → **Edit** → change **Chat history for new members** to *Visible*. Telegram converts the group. **Expected:** the bot keeps working there. `/rotation` still shows the same people and the next reminder arrives.

## 6. Alerts (M7), about 5 minutes, optional

1. Put your chat ID into `ADMIN_CHAT_IDS` of `docker-compose.test.yml` ([06-launch.md](06-launch.md), part D), start the stack again, and press **Start** in the test bot once.
2. To trigger an alert on purpose, disconnect the computer from the internet for about 20 minutes. This is not worth doing unless you want to see it: the alert paths are covered by automatic tests. If you skip this part, nothing is lost.

## 7. On the NAS (the first real deployment)

Only after parts 1 to 5 look fine.

1. Do guides [02](02-truenas-dataset.md) and [03](03-portainer-stack.md) if you haven't: the dataset and the Portainer stack with the **live** bot's token.
2. **Expected:** the container turns **healthy** within a minute, and `http://<truenas-ip>:8095` shows green lights.
3. Send `/start` to the **live** bot and set up your own address.
4. Then the launch steps in [06-launch.md](06-launch.md).

If the first image pull in Portainer fails with "denied" or "unauthorized", the access token for the GitHub image registry is the likely reason: see Steps 1 and 2 in [03-portainer-stack.md](03-portainer-stack.md).
