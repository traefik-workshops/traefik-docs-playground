#!/bin/sh
# Upgrades the Traefik release when values.yaml changed, then applies the
# workspace's manifests. With "delete", deletes the manifests instead.
set -eu
SRC=$(cd "$(dirname "$0")" && pwd)
. "$SRC/../lib.sh"

VALUES=$WS/values.yaml
STAMP=$PG/kubernetes/values.sha256

if [ "${1:-apply}" = delete ]; then
	manifests=$(workspace_manifests values.yaml)
	[ -n "$manifests" ] || { echo "No manifests in $WS"; exit 0; }
	echo "\$ kubectl delete -f" $(for f in $manifests; do basename "$f"; done)
	for f in $manifests; do cat "$f"; echo "---"; done | kubectl delete --ignore-not-found -f -
	exit 0
fi

sum=none
[ -f "$VALUES" ] && sum=$(sha256sum "$VALUES" | cut -d' ' -f1)
if [ "$sum" != "$(cat "$STAMP" 2>/dev/null)" ]; then
	values=""
	[ -f "$VALUES" ] && values="--values $VALUES"
	echo "\$ helm upgrade --install traefik traefik/traefik --namespace traefik --create-namespace $values"
	# shellcheck disable=SC2086
	helm upgrade --install traefik "$SRC/traefik-chart.tgz" \
		--namespace traefik --create-namespace \
		--values "$SRC/values-playground.yaml" $values
	echo "$sum" >"$STAMP"
else
	echo "values.yaml unchanged: Helm release left as is"
fi

manifests=$(workspace_manifests values.yaml)
[ -n "$manifests" ] || exit 0
echo "\$ kubectl apply -f" $(for f in $manifests; do basename "$f"; done)
for f in $manifests; do cat "$f"; echo "---"; done | kubectl apply -f -
