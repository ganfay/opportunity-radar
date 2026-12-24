#!/bin/bash
# Nightly backup of both databases, each one checked. Run by radar-backup.timer; keeps 14 days.
# Secrets are NOT in the backup: they also live on the laptop.
# Settings come from .env next to this file: RADAR_HOME, BACKUP_DIR, SPLIT_DB (empty = skip).
set -euo pipefail
umask 077
set -a; . "$(dirname "$(readlink -f "$0")")/.env"; set +a
dir="${BACKUP_DIR:?set it in .env}"
home="${RADAR_HOME:?set it in .env}"
split="${SPLIT_DB:-}"
day=$(date +%F)
mkdir -p "$dir"
fail=0

radar() {
	local tmp="$home/data/.backup.db"
	rm -f "$tmp"
	# sqlite3 backup API: a correct copy while the bot is writing (cp would miss the WAL)
	docker exec -i radar-tg python - <<'PY' || return 1
import os, sqlite3
d = os.path.expanduser("~/.local/share/opportunity-radar")
os.umask(0o077)
src = sqlite3.connect(f"file:{d}/radar.db?mode=ro", uri=True, timeout=30)
dst = sqlite3.connect(f"{d}/.backup.db")
src.backup(dst)
dst.execute("PRAGMA journal_mode=DELETE")
ok = dst.execute("PRAGMA integrity_check").fetchone()[0]
n = dst.execute("SELECT count(*) FROM opportunities").fetchone()[0]
assert ok == "ok" and n > 0, (ok, n)  # an empty database must not replace a good backup
print(f"radar: ok, {n} cards")
PY
	gzip -c "$tmp" > "$dir/.radar.part" || return 1
	rm -f "$tmp"
	gzip -t "$dir/.radar.part" || return 1
	mv "$dir/.radar.part" "$dir/radar-$day.db.gz"
}

splitcore() {
	docker exec "$split" sh -c 'pg_dump -Fc -U "$POSTGRES_USER" "$POSTGRES_DB"' > "$dir/.split.part" || return 1
	# readable to the end: a cut file fails here
	docker exec -i "$split" pg_restore -f /dev/null < "$dir/.split.part" || return 1
	mv "$dir/.split.part" "$dir/splitcore-$day.dump"
	echo "splitcore: ok"
}

radar || { echo "BACKUP FAILED: radar" >&2; fail=1; }
if [ -n "$split" ]; then splitcore || { echo "BACKUP FAILED: splitcore" >&2; fail=1; }; fi
# old copies go only when today's are good: a broken week must not eat the last good one
if [ "$fail" = 0 ]; then
	find "$dir" -maxdepth 1 -type f \( -name 'radar-*.db.gz' -o -name 'splitcore-*.dump' \) -mtime +14 -delete
fi
exit $fail
