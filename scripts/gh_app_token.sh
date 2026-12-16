#!/usr/bin/env bash
# Mint a short-lived GitHub App installation token (agentic-actor-coder) and print it.
# Usage: TOKEN=$(bash scripts/gh_app_token.sh)
set -euo pipefail
KEY="/home/sandbox/.secrets/agentic-actor-coder.2026-09-28.private-key.pem"
APPID="${AGENTIC_ACTOR_CODER_APPID:?}"
python3 - "$KEY" "$APPID" <<'PY'
import sys, time, jwt, json, urllib.request
key_path, app_id = sys.argv[1], sys.argv[2]
with open(key_path) as f:
    key = f.read()
now = int(time.time())
payload = {"iat": now - 60, "exp": now + 540, "iss": app_id}
token = jwt.encode(payload, key, algorithm="RS256")
def req(url, method="GET", data=None, tok=token):
    r = urllib.request.Request(url, method=method,
        headers={"Authorization": f"Bearer {tok}", "Accept": "application/vnd.github+json"},
        data=json.dumps(data).encode() if data else None)
    return urllib.request.urlopen(r).read()
insts = json.loads(req("https://api.github.com/app/installations"))
inst = insts[0]
tok = json.loads(req(f"https://api.github.com/app/installations/{inst['id']}/access_tokens", method="POST"))["token"]
print(tok)
PY
