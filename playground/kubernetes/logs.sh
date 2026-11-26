#!/bin/sh
while :; do
	kubectl -n traefik logs --follow --tail=200 deployment/traefik 2>/dev/null
	sleep 2
done
