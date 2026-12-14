# 3. Portainer: run the bot on your NAS

How it works, in short:

```
You push a change to GitHub
   → GitHub tests it and builds the Docker image (automatically)
   → you click one button in Portainer, and it pulls the new image and restarts the bot
```

Portainer doesn't read `.env` files, so the stack's settings are written out in the file [docker-compose.yml](../docker-compose.yml). **You paste that file into Portainer's "Web editor" and type your bot token there.** That way the token exists only in Portainer and never reaches GitHub.

> **Never write the real bot token into `docker-compose.yml` in the repository.** The file is uploaded to GitHub with every change, and anyone who has the token controls your bot. If it ever happens by accident, create a new token in BotFather (see [01-botfather.md](01-botfather.md), part B).

Your image on GitHub is **private**, so Portainer needs one read-only GitHub token to download it:

| Token | What it allows | Where it goes |
|---|---|---|
| **Token** (classic) | Download Docker images ("read packages") | Portainer → Registries |

Menu names in GitHub and Portainer change now and then. Look for the closest match if something is named a little differently.

## Step 0: make sure the first image exists

Portainer can only pull an image that GitHub has built.

1. Open `https://github.com/ctandi/telegram-muellbot` and click **Actions**.
2. The latest run for the `main` branch must show a **green check mark** (both jobs, `test` and `image`).
3. Then click your profile picture → **Your profile** → **Packages**. You should see **telegram-muellbot**.

## Shortcut: make the image public (then Steps 1 and 2 are not needed)

The bot contains no secrets (the token lives only in Portainer), so the image may be public. Making the **repository** public does **not** make the **image** public: it is a separate setting.

1. GitHub → your profile picture → **Your profile** → **Packages** → **telegram-muellbot**.
2. **Package settings** (right side) → at the bottom **Danger Zone** → **Change visibility** → **Public** → type the package name to confirm.
3. Skip Steps 1 and 2 below and go on with Step 3. Portainer can then pull the image without logging in.

## Step 1: create the GitHub token (download the image)

Only needed while the image is private.

GitHub's image registry doesn't support fine-grained tokens yet, so this one is a "classic" token.

1. Same place: **Developer settings** → **Personal access tokens** → **Tokens (classic)** → **Generate new token** → **Generate new token (classic)**.
2. **Note:** `portainer-ghcr-read`.
3. **Expiration:** pick a date.
4. Tick **only** `read:packages`. Nothing else.
5. **Generate token** and copy it.

## Step 2: tell Portainer about the image registry

1. In Portainer click **Registries** (left menu) → **Add registry**.
2. Choose **Custom registry**.
3. **Name:** `GitHub (ghcr.io)`
4. **Registry URL:** `ghcr.io`
5. Turn **Authentication** on.
6. **Username:** `ctandi`
7. **Password:** paste the token from Step 1.
8. Click **Add registry**.

## Step 3: create the stack

1. Open [docker-compose.yml](../docker-compose.yml) on GitHub (or in your project folder) and copy the whole content.
2. In Portainer choose your environment (usually **local**), then **Stacks** → **Add stack**.
3. **Name:** `muellbot`
4. **Build method:** choose **Web editor**, and paste the content into the editor.
5. In the editor change **three things** (everything else stays as it is):

   | Line | What to enter |
   |---|---|
   | `TELEGRAM_TOKEN: "PASTE-YOUR-BOT-TOKEN-HERE"` | the token of the **live** bot from BotFather ([01-botfather.md](01-botfather.md)). Keep the quotes. |
   | `- /mnt/tank/apps/muellbot:/data` | only the part **before** the `:`: the path of your dataset ([02-truenas-dataset.md](02-truenas-dataset.md)), unless it already is `/mnt/tank/apps/muellbot` |
   | `- "8095:8080"` | only if the port 8095 is already used by something else: change the **first** number |

   Optional: put your Telegram chat ID between the quotes of `ADMIN_CHAT_IDS` if you want alerts when something needs attention. How to find the number is in [06-launch.md](06-launch.md), part D.
6. Leave **Environment variables** empty. Everything is in the file.
7. Click **Deploy the stack**.

## Step 4: check that it works

1. **Containers** → **muellbot**. The status should become **running**, and after about 30 seconds the health should say **healthy**.
2. Open the status page in your browser: `http://<IP of your NAS>:8095` (use the port from the compose file). Everything should be green: **Telegram**, **Scheduler**, **Datenbank**.
3. In Telegram open your bot and send `/start`. It should greet you, and the button should switch between German and English.

> The status page has no password. That's fine inside your home network, but **never forward its port on your router**.

## Updating

The image is rebuilt on GitHub after every change. To get the new version onto your NAS:

1. Wait until the build on GitHub (**Actions**) shows a green check mark.
2. In Portainer open **Stacks** → **muellbot** → **Editor**.
3. Turn on **Re-pull image** and click **Update the stack**.

Your token stays in the editor, so you don't have to enter it again.

**If `docker-compose.yml` itself changed** (the update notes will say so), compare it with your copy in the editor and copy over the new lines. Keep your own token, path and port.

**Going back to an older version:** every build also gets a tag like `sha-1a2b3c4`. In the editor you can use that tag instead of `latest` in the `image:` line. Ask for help if you need this.

## Renewing the token

The token expires on the date you chose. **Shortly before that**, repeat Step 1 to create a new one, then in Portainer open **Registries** → **GitHub (ghcr.io)**, paste the new token as the password and click **Update**.

If the token has expired, the bot keeps running, but updating it stops working until you renew the token.

## If something goes wrong

Look at **Containers** → **muellbot** → **Logs** (the page icon). Typical cases:

| What you see | What it means |
|---|---|
| `invalid configuration: TELEGRAM_TOKEN is not set` | The token line in the stack's editor is empty. |
| `TELEGRAM_TOKEN does not look like a bot token` | The token was pasted incompletely (check for a missing part or spaces), or it's still the placeholder `PASTE-YOUR-BOT-TOKEN-HERE`. |
| Status page: **Telegram** is red, logs say `unauthorized` | Telegram rejects the token. Get a fresh one from BotFather ([01-botfather.md](01-botfather.md), part B). |
| Status page: **Telegram** is red, logs say `no such host` / `timeout` | The NAS can't reach the internet (DNS or firewall). |
| `unable to open database file` / `permission denied` | The dataset has the wrong owner ([02-truenas-dataset.md](02-truenas-dataset.md), step B). |
| Portainer: image pull fails with `denied` or `unauthorized` | The token is wrong or expired, or the first image hasn't been built yet (Step 0). |
