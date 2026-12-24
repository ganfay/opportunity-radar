#!/bin/bash
# Laptop side, once: copy the database, the newest model and the config to an empty server folder.
#   push-data.sh user@host [folder on the server, default "radar"]
# Refuses to run while anything on the laptop still uses the database.
set -euo pipefail
umask 077
host="${1:?usage: push-data.sh user@host [folder]}"
to="${2:-radar}"
data="${XDG_DATA_HOME:-$HOME/.local/share}/opportunity-radar"
conf="$HOME/.config/opportunity-radar"
[[ "$to" =~ ^[A-Za-z0-9._/-]+$ ]] || { echo "bad folder name: $to" >&2; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/data/models" "$tmp/config" "$tmp/web"
python3 - "$data/radar.db" "$tmp/data/radar.db" <<'PY'
import glob, os, sqlite3, sys
src, dst = sys.argv[1:]
busy = set()
for fd in glob.glob("/proc/[0-9]*/fd/*"):
    try:
        if os.readlink(fd).startswith(src): busy.add(fd.split("/")[2])
    except OSError: pass
if busy:
    sys.exit(f"stop these processes first, they use the database: {' '.join(sorted(busy))}")
s = sqlite3.connect(f"file:{src}?mode=ro", uri=True)
d = sqlite3.connect(dst)
s.backup(d)  # a complete copy: a plain cp would miss what is still in radar.db-wal
d.execute("PRAGMA journal_mode=DELETE")
ok = d.execute("PRAGMA integrity_check").fetchone()[0]
n = d.execute("SELECT count(*) FROM opportunities").fetchone()[0]
if ok != "ok" or n == 0: sys.exit(f"bad copy: {ok}, {n} cards")
print(f"database: ok, {n} cards")
PY
model=$(ls -1 "$data"/models/*.joblib 2>/dev/null | tail -n 1 || true)
[ -z "$model" ] || cp "$model" "$tmp/data/models/"
for f in secrets.env goals.md google-client.json google-token.json; do
	[ ! -f "$conf/$f" ] || cp "$conf/$f" "$tmp/config/"
done
# the board is on the internet: it gets only what it needs, no tokens
grep -E '^(WEB_PASSWORD_HASH|RADAR_ADULT_FROM)=' "$conf/secrets.env" > "$tmp/web/secrets.env" || true

tar -C "$tmp" -cf - data config web | ssh "$host" "umask 077; mkdir -p '$to' && cd '$to' || exit 1
	for f in data/radar.db config/secrets.env; do
		[ ! -e \$f ] || { echo \"the server already has $to/\$f: not touched\" >&2; exit 1; }
	done
	rm -f data/radar.db-wal data/radar.db-shm && tar -xf - && ls data config web"
echo "copied to $host:$to"
