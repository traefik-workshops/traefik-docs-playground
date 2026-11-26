#!/bin/sh
PG=${PLAYGROUND_STATE:-/tmp/playground}
mkdir -p "$PG/logs"
touch "$PG/logs/traefik.log"
exec tail -n 200 -F "$PG/logs/traefik.log"
