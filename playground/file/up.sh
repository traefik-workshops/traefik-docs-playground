#!/bin/sh
# Starts whoami backends and Traefik with the configuration in the workspace.
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"

step "Starting whoami backends"
daemon "$LOGS/whoami-1.log" whoami --port 8081 --name whoami-1
daemon "$LOGS/whoami-2.log" whoami --port 8082 --name whoami-2
daemon "$LOGS/whoami-v2.log" whoami --port 8083 --name whoami-v2

step "Starting Traefik"
sh "$SRC/apply.sh"

step "Ready"
cat <<EOF

  Traefik        static configuration in $WS/traefik.yml, logs in $LOGS/traefik.log
  Backends       whoami-1 on :8081, whoami-2 on :8082, whoami-v2 on :8083

EOF
