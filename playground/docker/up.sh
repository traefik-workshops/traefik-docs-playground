#!/bin/sh
# Starts dockerd with crun and the pgnet network driver, then the compose
# project in the workspace.
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"

# The kernel has no cgroup controllers but pids, no BPF and no netfilter:
# crun runs without cgroups, and pgnet replaces the bridge driver.
mkdir -p /etc/docker /usr/local/bin "${HOME:-/root}/.docker/cli-plugins"
# dockerd's BuildKit refuses to start without a runc binary.
ln -sf "$(command -v crun)" /usr/local/bin/runc
ln -sf "$(dirname "$(command -v docker-compose)")/../libexec/docker/cli-plugins/docker-compose" \
	"${HOME:-/root}/.docker/cli-plugins/docker-compose"
cat >/etc/docker/daemon.json <<JSON
{
  "runtimes": {"crun": {"path": "$(command -v crun)", "runtimeArgs": ["--cgroup-manager=disabled"]}},
  "default-runtime": "crun",
  "iptables": false,
  "ip6tables": false,
  "bridge": "none",
  "userland-proxy": false,
  "max-concurrent-downloads": 2,
  "hosts": ["unix:///run/docker-engine.sock"]
}
JSON

step "Starting dockerd"
daemon "$LOGS/pgnet.log" "$SRC/pgnet"
wait_for 10 test -S /run/docker/plugins/pgnet.sock || fail "pgnet did not start" "$LOGS/pgnet.log"
daemon "$LOGS/dockerd.log" dockerd
wait_for 60 test -S /run/docker-engine.sock || fail "dockerd did not start" "$LOGS/dockerd.log"
# Clients, Traefik included, use the default socket: pgnet serves it to add
# the container ports dockerd leaves out for its network.
daemon "$LOGS/pgnet-api.log" "$SRC/pgnet" -docker-socket /var/run/docker.sock -engine-socket /run/docker-engine.sock
wait_for 60 docker info || fail "dockerd did not start" "$LOGS/dockerd.log"

step "Loading the preloaded images"
for img in "$PLAYGROUND"/images/*.tar; do
	[ -f "$img" ] && docker load --quiet --input "$img"
done

step "Starting the compose project (the first run pulls the images)"
sh "$SRC/apply.sh" || printf '\033[33mThe compose project did not start; fix compose.yml or press Apply to retry.\033[0m\n'

step "Ready"
cat <<TXT

  Docker         docker and docker compose are configured, the project is $WS/compose.yml
  Traefik        the ports compose.yml publishes (:80 and :8080 in the examples)

TXT
