# Helpers shared by the playground scripts (busybox ash). Source it after
# setting SRC to the directory of the calling script.

PLAYGROUND=$(dirname "$SRC")
PG=${PLAYGROUND_STATE:-/tmp/playground}
WS=${PLAYGROUND_WORKSPACE:-/workspace}
LOGS=$PG/logs
mkdir -p "$LOGS"

[ -f /etc/hosts ] || printf '127.0.0.1\tlocalhost\n::1\tlocalhost\n' >/etc/hosts
if [ ! -f /etc/ssl/certs/ca-certificates.crt ] && [ -f "$PLAYGROUND/ca-certificates.crt" ]; then
	mkdir -p /etc/ssl/certs
	cp "$PLAYGROUND/ca-certificates.crt" /etc/ssl/certs/ca-certificates.crt
fi

t0=$(date +%s)
step() { printf '\033[1;36m==>\033[0m %s \033[2m(+%ss)\033[0m\n' "$1" "$(($(date +%s) - t0))"; }
fail() { printf '\033[1;31mERROR:\033[0m %s\n' "$1" >&2; [ -n "${2:-}" ] && tail -n 20 "$2" >&2; exit 1; }

# Waits up to $1 seconds for the command in $2.. to succeed.
wait_for() {
	timeout=$1; shift
	deadline=$(($(date +%s) + timeout))
	until "$@" >/dev/null 2>&1; do
		[ "$(date +%s)" -ge "$deadline" ] && return 1
		usleep 300000
	done
}

# Daemons get their own session so a Ctrl-C at the prompt does not reach them.
daemon() {
	log=$1; shift
	setsid "$@" >"$log" 2>&1 </dev/null &
}

# The workspace files in a stable order, without the one named in $1.
workspace_manifests() {
	for f in "$WS"/*.yaml "$WS"/*.yml "$WS"/*.json; do
		[ -f "$f" ] && [ "$(basename "$f")" != "${1:-}" ] && echo "$f"
	done
	return 0
}
