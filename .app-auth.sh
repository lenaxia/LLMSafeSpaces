#!/usr/bin/env bash
# Mint a short-lived GitHub App installation token for agentic-actor-coder.
# Usage: source .app-auth.sh   -> sets APP_INSTALL_TOKEN in the current shell.
set -euo pipefail

APPID="${AGENTIC_ACTOR_CODER_APPID:?AGENTIC_ACTOR_CODER_APPID not set}"
KEYFILE=$(ls -t /home/sandbox/.secrets/agentic-actor-coder.*.private-key.pem | head -1)

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }

now=$(date +%s)
header=$(printf '{"alg":"RS256","typ":"JWT"}' | b64url)
payload=$(printf '{"iss":"%s","iat":%s,"exp":%s}' "$APPID" "$((now-30))" "$((now+540))" | b64url)
signed="${header}.${payload}"
sig=$(printf '%s' "$signed" | openssl dgst -sha256 -sign "$KEYFILE" | b64url)
jwt="${signed}.${sig}"

insts=$(curl -sf -H "Authorization: Bearer ${jwt}" \
  -H "Accept: application/vnd.github+json" \
  https://api.github.com/app/installations)
inst_id=$(printf '%s' "$insts" | jq -r '.[0].id')

APP_INSTALL_TOKEN=$(curl -sf -X POST \
  -H "Authorization: Bearer ${jwt}" \
  -H "Accept: application/vnd.github+json" \
  "https://api.github.com/app/installations/${inst_id}/access_tokens" \
  | jq -r '.token')
export APP_INSTALL_TOKEN
echo "minted installation token for installation ${inst_id} (repo: $(printf '%s' "$insts" | jq -r '.[0].account.login'))"
