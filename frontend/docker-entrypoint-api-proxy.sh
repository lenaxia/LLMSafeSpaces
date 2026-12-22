#!/bin/sh
# Rewrite the /api/ nginx location block from its default tripwire
# (return 502 — correct for the normal ALB Ingress path, where /api/*
# should never reach this container at all) to a real proxy_pass, when
# this frontend is fronted by the Tunnels sidecar instead. The Tunnels
# CLI forwards every path to this container with no separate ingress
# routing layer in front of it, so without this, /api/* always 502s —
# caught live, 2026-12-22, via a real failed registration attempt
# (tunnel reached /register fine; every /api/v1/* call came back 502).
#
# Needs /etc/nginx/conf.d to be a writable volume (readOnlyRootFilesystem
# otherwise blocks this) and a copy-config init container seeding it
# from the image's baked-in default.conf, same pattern as the existing
# copy-html init container for /usr/share/nginx/html.
set -e

if [ "${TUNNELS_SIDECAR_MODE:-0}" != "1" ]; then
  exit 0
fi

API_UPSTREAM="${TUNNELS_API_UPSTREAM:-http://llmsafespaces-api.llmsafespaces.svc.cluster.local:8080}"
CONF=/etc/nginx/conf.d/default.conf

awk -v upstream="$API_UPSTREAM" '
  /location \/api\/ \{/ { print; print "        proxy_pass " upstream "/api/;"; print "        proxy_set_header Host $host;"; print "        proxy_set_header X-Real-IP $remote_addr;"; print "        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;"; print "        proxy_set_header X-Forwarded-Proto $scheme;"; in_block=1; next }
  in_block && /return 502;/ { next }
  in_block && /\}/ { in_block=0 }
  { print }
' "$CONF" > "${CONF}.tmp"

mv "${CONF}.tmp" "$CONF"
