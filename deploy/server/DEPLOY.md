# opportunity-radar on a server

One small VPS (2 GB RAM), Docker, no published ports for the radar itself.

```
laptop                                   server
------                                   ------
Antigravity (LLM), hourly  --ssh key-->  ssh-gate.sh -> radar-tg   Telegram bot, collect, MCP, digest
                                                        radar-web  the board     <- Caddy (HTTPS)
                                         timers:        radar-ml (03:30), backup.sh (04:15)
```

**One database and one bot.** Two bots with one token steal messages from each other, and two databases
drift apart. After the move the laptop only calls the server through `radar-remote`.

The LLM step stays on the laptop. When the laptop is off, the bot, the board and the reminders work, but no
new cards appear.

Measured on 2 vCPU / 2 GB: image build 2 minutes (1.2 GB peak), bot and board under 50 MB, retrain 150 MB.

## 1. Prepare the server

As a normal user in the `docker` group (`id -u` = `RADAR_UID`):

```bash
umask 077 && mkdir -p ~/radar && cd ~/radar
git clone https://github.com/ganfay/opportunity-radar.git repo
cd repo/deploy/server
cp .env.example .env && nano .env      # RADAR_HOME, BACKUP_DIR, uid/gid
docker compose build radar-tg
```

## 2. The laptop's key

A separate key without a passphrase, because Antigravity runs unattended. `ssh-gate.sh` lets it run only
the radar's commands: no shell, no port forwarding, no files.

```bash
ssh-keygen -t ed25519 -N '' -f ~/.ssh/radar_server -C radar-laptop          # laptop
```

On the server, one line in `~/.ssh/authorized_keys` (full path, the `.pub` content at the end):

```
restrict,command="/home/you/radar/repo/deploy/server/ssh-gate.sh" ssh-ed25519 AAAA... radar-laptop
```

On the laptop, in `~/.ssh/config`:

```
Host radar-server
    HostName 203.0.113.10
    User you
    IdentityFile ~/.ssh/radar_server
    IdentitiesOnly yes
```

Check: `ssh radar-server ls` answers `not allowed`.

## 3. The move

Keep this order: the laptop stops first, the server starts last.

1. **Laptop:** switch the Antigravity schedule off, close Antigravity, then
   `systemctl --user disable --now radar-tg.service radar-ml.timer`.
2. **Laptop:** `./deploy/server/push-data.sh you@server`. It copies the database, the newest model and the
   config. It stops if something still uses the database, or if the server already has one.
3. **Server:** `docker compose up -d radar-tg && docker logs radar-tg` must say `tg serve: listening`.
   Send `/top` to the bot.
4. **Server:** `docker exec radar-tg radar collect all` must print a run for every source (`gmail run` too).
5. **Laptop:** rename the old binary and `radar.db`, so a forgotten call fails loudly instead of filling
   an old database.
6. **Laptop:** put `deploy/server/radar-remote` in place of `radar` everywhere Antigravity has it: the MCP
   config, the prompt of the schedule, and the lists of allowed commands. Run the schedule once by hand and
   watch it, and once more after a suspend: the MCP server now depends on an SSH connection.

Slack sees a new address when `collect` runs on the server and may end the session. Then the digest says
"slack session expired": put a fresh `SLACK_XOXC` / `SLACK_D_COOKIE` into `config/secrets.env`.

The Google login needs a browser: run `radar google login` on the laptop, then copy `google-token.json` to
`config/` (mode 0600) and `docker compose restart radar-tg`.

**Going back:** switch the schedule off, `docker compose down` and
`systemctl --user disable --now radar-ml.timer radar-backup.timer` on the server. On the laptop remove
`radar.db`, `radar.db-wal` and `radar.db-shm`, copy the server's `data/radar.db` there, put the old paths
back, then start the laptop units.

## 4. Timers: retrain and backup

```bash
loginctl enable-linger                 # once: timers run without a login (if refused: sudo loginctl enable-linger "$USER")
./systemd/install.sh
systemctl --user start radar-backup.service && journalctl --user -u radar-backup -n 5
```

Backups are checked and kept 14 days in `BACKUP_DIR`. They sit on the same disk as the data, so keep a
second copy on the laptop: `radar-remote backup ~/some-folder` (outside any git repository).

Restore: `./restore.sh ~/backups/radar-YYYY-MM-DD.db.gz`. It checks the backup first and keeps the current
database as `radar.db.before-restore`.

## 5. The board (needs a domain)

The DNS `A` record of the domain must point to the server first: Caddy asks for the certificate at start.

```bash
docker run --rm -it opportunity-radar:local web passwd   # only if web/secrets.env has no WEB_PASSWORD_HASH yet
cd edge && cp .env.example .env && nano .env && docker compose up -d    # Caddy and the networks first
cd .. && docker compose up -d radar-web
```

Another project gets its own network and its own block in `edge/Caddyfile`. Publish no other ports: Docker
opens a published port to the internet past `ufw`.

## Update

```bash
cd ~/radar/repo && git pull && cd deploy/server
docker compose build radar-tg && docker compose up -d radar-tg     # and radar-web, if the board is on
docker restart edge-caddy                                          # only if edge/Caddyfile changed
docker image prune -f
```
