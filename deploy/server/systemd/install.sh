#!/bin/sh
# Server timers: nightly retrain and backup. They need the user's systemd to run without a login:
#   loginctl enable-linger      (once; if refused, the same with sudo and your user name)
set -eu
here=$(dirname "$(readlink -f "$0")")
dir=$(dirname "$here")
units="$HOME/.config/systemd/user"
[ -f "$dir/.env" ] || { echo "no $dir/.env: copy .env.example first" >&2; exit 1; }
if [ "$(loginctl show-user "$USER" -p Linger --value 2>/dev/null)" != yes ]; then
	echo "first run: loginctl enable-linger" >&2
	exit 1
fi
mkdir -p "$units"
for f in "$here"/*.service "$here"/*.timer; do
	sed "s|@DIR@|$dir|" "$f" > "$units/$(basename "$f")"
done
systemctl --user daemon-reload
systemctl --user enable --now radar-ml.timer radar-backup.timer
# the AI step only after its login (DEPLOY.md, "Without a laptop"): install.sh ai
[ "${1:-}" != ai ] || systemctl --user enable --now radar-ai.timer
systemctl --user list-timers 'radar-*' --no-pager
