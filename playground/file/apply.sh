#!/bin/sh
# Copies the workspace to /etc/traefik. Traefik restarts when traefik.yml
# changed; other files are dynamic configuration, which the file provider
# reloads by itself.
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"

ETC=/etc/traefik
PID=$PG/traefik.pid
mkdir -p "$ETC"
[ -f "$WS/traefik.yml" ] || fail "$WS/traefik.yml is missing"

restart=1
if [ -f "$PID" ] && kill -0 "$(cat "$PID")" 2>/dev/null && cmp -s "$WS/traefik.yml" "$ETC/traefik.yml"; then
	restart=0
fi

for f in "$ETC"/*; do
	[ -e "$f" ] && [ ! -e "$WS/$(basename "$f")" ] && rm -rf "$f"
done
for f in "$WS"/*; do
	[ -f "$f" ] && ! cmp -s "$f" "$ETC/$(basename "$f")" && cp "$f" "$ETC/"
done

if [ "$restart" = 0 ]; then
	echo "traefik.yml unchanged: the file provider reloads the dynamic configuration"
	exit 0
fi

if [ -f "$PID" ]; then
	echo "Restarting Traefik with the new static configuration"
	kill "$(cat "$PID")" 2>/dev/null || true
	wait_for 10 sh -c "! kill -0 $(cat "$PID") 2>/dev/null" || kill -9 "$(cat "$PID")" 2>/dev/null || true
fi
cd "$ETC"
setsid traefik --configFile="$ETC/traefik.yml" >>"$LOGS/traefik.log" 2>&1 </dev/null &
echo $! >"$PID"
sleep 2
kill -0 "$(cat "$PID")" 2>/dev/null || fail "Traefik exited" "$LOGS/traefik.log"
echo "Traefik is running (pid $(cat "$PID"))"
