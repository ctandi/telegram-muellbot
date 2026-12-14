# 2. TrueNAS: a dataset for the bot's data

The bot stores everything (users, addresses, pickup dates) in **one small database file**. That file needs a permanent home on your NAS, so it survives updates and restarts of the container. In TrueNAS such a folder with its own settings is called a **dataset**.

This guide is written for **TrueNAS SCALE 24.10 (Electric Eel)**. Menu names may differ a little in other versions. What matters is the goal: *a dataset that belongs to the user `apps` (ID 568)*, because the container runs as that user.

## A. Create the dataset

1. Open the TrueNAS web interface and go to **Datasets** (left menu).
2. Click the **pool** where apps data should live (for example `tank`). If you already keep an `apps` dataset for other containers, click that one instead.
3. Click **Add Dataset** (top right).
4. Fill in:
   - **Name:** `muellbot`
   - **Dataset Preset:** **Apps** *(this sets the right permissions for container data)*
5. Leave everything else as it is and click **Save**.

## B. Check who owns it

1. Click the new `muellbot` dataset in the list.
2. Look at the **Permissions** card on the right.
3. The owner should be user **`apps`** and group **`apps`**.
4. If it shows something else (for example `root`):
   1. Click **Edit** on the Permissions card.
   2. Set **User** to `apps` and **Group** to `apps`.
   3. Tick the boxes that apply the user and group, then click **Save**.

## C. Write down the path

On the dataset's page, find **Path**. It looks like `/mnt/tank/muellbot` (or `/mnt/tank/apps/muellbot`, depending on where you created it).

You'll enter this path in the stack's compose file in Portainer, on the line `- /mnt/tank/apps/muellbot:/data` (only the part before the `:`, see [03-portainer-stack.md](03-portainer-stack.md)). If your path is exactly `/mnt/tank/apps/muellbot`, you don't need to change anything.

## D. Backups (recommended)

The database is the only thing worth backing up.

1. Go to **Data Protection** → **Periodic Snapshot Tasks** → **Add**.
2. **Dataset:** your `muellbot` dataset.
3. A daily schedule that keeps the snapshots for two weeks is plenty.
4. Save.

A snapshot is taken instantly and while the bot is running. The database is built to survive this, just like a power cut. (Later versions of the bot also create their own backup copy every night.)

## If the bot can't write its data

Signs: in Portainer the container keeps restarting, and its **logs** say something like `unable to open database file` or `permission denied`.

Almost always the owner of the dataset is wrong. Repeat **step B** and then restart the container.
