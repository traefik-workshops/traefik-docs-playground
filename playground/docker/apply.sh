#!/bin/sh
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"
. "$SRC/profile.sh"

[ -f "$WS/compose.yml" ] || fail "$WS/compose.yml is missing"
cd "$WS"
echo "\$ docker compose up --detach --remove-orphans"
# Image pulls go through the browser's network relay and sometimes time out.
for attempt in 1 2 3; do
	docker compose --progress plain up --detach --remove-orphans && exit 0
	[ "$attempt" -lt 3 ] && printf '\033[33mRetrying (%s/3)\033[0m\n' "$((attempt + 1))"
done
exit 1
