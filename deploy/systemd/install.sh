#!/bin/sh
# Install (or restore) the always-on Telegram bot: ./deploy/systemd/install.sh
# Replaces the old 15-minute radar-tg-sync timer: two getUpdates readers would conflict.
set -e
mkdir -p ~/.config/systemd/user
systemctl --user disable --now radar-tg-sync.timer 2>/dev/null || true
rm -f ~/.config/systemd/user/radar-tg-sync.timer ~/.config/systemd/user/radar-tg-sync.service
cp "$(dirname "$0")"/radar-tg.service "$(dirname "$0")"/radar-ml.service "$(dirname "$0")"/radar-ml.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now radar-tg.service
systemctl --user restart radar-tg.service
systemctl --user enable --now radar-ml.timer
systemctl --user status radar-tg.service --no-pager | head -5
