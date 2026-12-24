#!/bin/bash
# Put a backup back: restore.sh ~/backups/radar-YYYY-MM-DD.db.gz
# The backup is unpacked and checked first; the current database stays as radar.db.before-restore.
set -euo pipefail
umask 077
cd "$(dirname "$(readlink -f "$0")")"
file=$(readlink -f "${1:?usage: restore.sh radar-YYYY-MM-DD.db.gz}")
. ./.env
data="${RADAR_HOME:?set it in .env}/data"
new="$data/radar.db.new"
trap 'rm -f "$new"' EXIT
gunzip -c "$file" > "$new"
docker compose run --rm -T --no-deps --entrypoint python radar-ml - <<'PY'
import os, sqlite3
d = sqlite3.connect("file:" + os.path.expanduser("~/.local/share/opportunity-radar/radar.db.new") + "?mode=ro", uri=True)
ok = d.execute("PRAGMA integrity_check").fetchone()[0]
n = d.execute("SELECT count(*) FROM opportunities").fetchone()[0]
assert ok == "ok" and n > 0, (ok, n)
print(f"backup: ok, {n} cards")
PY
running=$(docker compose ps --services --status running)
docker compose stop
if [ -e "$data/radar.db" ]; then
	# the write-ahead log belongs to this file: keep them together
	for x in "" -wal -shm; do
		rm -f "$data/radar.db.before-restore$x"
		[ ! -e "$data/radar.db$x" ] || mv "$data/radar.db$x" "$data/radar.db.before-restore$x"
	done
fi
mv "$new" "$data/radar.db"
[ -z "$running" ] || docker compose up -d $running
echo "restored: $file"
