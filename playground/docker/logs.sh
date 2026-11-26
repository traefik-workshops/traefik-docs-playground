#!/bin/sh
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"
. "$SRC/profile.sh"
while :; do
	docker compose logs --follow --no-log-prefix --tail 200 traefik 2>/dev/null
	sleep 2
done
