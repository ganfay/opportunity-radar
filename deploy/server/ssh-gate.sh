#!/bin/sh
# Forced command for the laptop's automation key: it can run these radar commands and nothing else.
# ~/.ssh/authorized_keys on the server, one line:
#   restrict,command="/home/you/radar/repo/deploy/server/ssh-gate.sh" ssh-ed25519 AAAA... radar-laptop
c=radar-tg
case "$SSH_ORIGINAL_COMMAND" in
"mcp") exec docker exec -i "$c" radar mcp ;;
"collect all") exec docker exec "$c" radar collect all ;;
"digest send")
	# stdin = the AI note (may be empty). radar deletes the file once the note is delivered:
	# tell the laptop, so a retry does not send it twice.
	exec docker exec -i "$c" sh -c '
		f=$(mktemp) && cat > "$f" || exit 1
		had=$(wc -c < "$f")
		radar digest send -note-file "$f"; code=$?
		[ "$had" -gt 0 ] && [ ! -e "$f" ] && echo "radar-gate: note delivered" >&2
		rm -f "$f"
		exit $code' ;;
"top" | "runs" | "stats") exec docker exec "$c" radar "$SSH_ORIGINAL_COMMAND" ;;
"backup")
	# the newest checked copy of the radar's database, for a second copy off this server
	. "$(dirname "$(readlink -f "$0")")/.env"
	f=$(ls -1 "$BACKUP_DIR"/radar-*.db.gz 2>/dev/null | tail -n 1)
	[ -n "$f" ] || { echo "radar-gate: no backup yet" >&2; exit 1; }
	[ -n "$(find "$f" -mtime -2)" ] || echo "radar-gate: WARNING: the newest backup is old: $(basename "$f")" >&2
	exec cat "$f" ;;
*)
	echo "radar-gate: not allowed" >&2
	exit 126
	;;
esac
