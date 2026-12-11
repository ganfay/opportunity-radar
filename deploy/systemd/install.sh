#!/bin/sh
# Install (or restore) the user services: ./deploy/systemd/install.sh
#   radar-tg.service  always-on Telegram bot (long polling, reminders)
#   radar-ml.timer    nightly model retrain (03:30, or at the next boot if the machine was off)
# Units in the repo say @RADAR_DIR@; it is replaced with this checkout's path.
# Replaces the old 15-minute radar-tg-sync timer: two getUpdates readers would conflict.
set -e
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
dest="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
mkdir -p "$dest"
systemctl --user disable --now radar-tg-sync.timer 2>/dev/null || true
rm -f "$dest/radar-tg-sync.timer" "$dest/radar-tg-sync.service"
for u in radar-tg.service radar-ml.service radar-ml.timer; do
	sed "s#@RADAR_DIR@#$repo#g" "$here/$u" > "$dest/$u"
done
systemctl --user daemon-reload
systemctl --user enable --now radar-tg.service
systemctl --user restart radar-tg.service
systemctl --user enable --now radar-ml.timer
systemctl --user status radar-tg.service --no-pager | head -5
