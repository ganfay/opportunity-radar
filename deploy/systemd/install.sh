#!/bin/sh
# Install (or restore) the Telegram sync timer: ./deploy/systemd/install.sh
set -e
mkdir -p ~/.config/systemd/user
cp "$(dirname "$0")"/radar-tg-sync.service "$(dirname "$0")"/radar-tg-sync.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now radar-tg-sync.timer
systemctl --user list-timers radar-tg-sync.timer --no-pager
