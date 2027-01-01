#!/usr/bin/env bash
# pin-bump-gate.sh — coverage audit S3: a harness pin bump cannot pass CI
# without the real-binary legs having run green against the NEW pin.
#
# Usage: pin-bump-gate.sh <base_ref> <head_ref>
#   env: ORIGIN_PLUGIN_PIN_RESULT  needs.origin-plugin-pin.result
#        TEST_RESULT               needs.test.result
#        LINT_RESULT               needs.lint.result
#        MALWARE_SCAN_RESULT       needs.malware-scan.result
#
# Why: the automated bump PRs (opencode-version-bump.yml,
# pi-version-bump.yml) are opened with GITHUB_TOKEN, and GITHUB_TOKEN
# events trigger no pull_request workflow run — #2350 (opencode
# 2.4.5 → 2.5.1) and #2351 (pi 1.8.0 → 1.10.0) merged with ZERO CI runs.
# The bump workflows now dispatch ci.yml on the bump branch; this gate is
# the job that run must turn green. It is a no-op pass for any change
# that leaves both pins alone.
#
# On a pin change it requires:
#   - opencode (ARG OPENCODE_VERSION, runtimes/opencode/Dockerfile):
#       origin-plugin-pin == success — the real-binary legs at the
#       Dockerfile pin (lifecycle, binary contract, permission tiers incl.
#       the positive-capability legs, the IRSA credential-delivery leg,
#       livestream, the real-browser cell). The per-leg `--- PASS:` greps
#       inside origin-plugin-pin (the S3 sibling PRs #2608 and #2612) make
#       a skipped positive-capability or IRSA leg red, so the job result
#       this gate reads carries them. Plus the golden-fixture refresh
#       (#942).
#   - pi (ARG PI_VERSION, runtimes/pi/Dockerfile): test == success and
#       lint == success (the pi drift gates and RPC fixtures), plus
#       origin-plugin-pin == success (the agentd real-binary legs ship in
#       the same agentd image), plus the fixture refresh
#       (scripts/pi-bump-gate.sh).
# Both also require malware-scan == success: the ClamAV build-input scan
# (.github/workflows/malware-scan-run.yml, docs/security/malware-scan.md)
# over the new pin's downloads and the built runtime images. A harness
# bump changes the resolved download set, so the scan runs rather than
# passing as "nothing changed" (the GuardDuty p4-windows incident: the pi
# 1.8.0 -> 1.10.0 bump, #2351, brought in the flagged archive).
# A skipped or cancelled leg is a FAIL: "did not run" is never green.
set -uo pipefail

BASE="${1:?usage: pin-bump-gate.sh <base_ref> <head_ref>}"
HEAD="${2:?usage: pin-bump-gate.sh <base_ref> <head_ref>}"

pin_of() { # $1 ref, $2 file, $3 ARG name
  git show "$1:$2" 2>/dev/null | grep -oE "^ARG $3=[0-9.]+" | head -1 | cut -d= -f2
}

# Fail closed on an unreadable pin. An empty read on both sides would make
# changed() see "no change" and pass a real bump green — the silent-green
# class this gate exists to prevent (the opencode pin has moved once
# already: runtimes/base → runtimes/opencode). So:
#   - HEAD: the pin file must exist at the scripted path and carry a
#     parseable `ARG <NAME>=<x.y.z>`; otherwise the gate FAILS loudly and
#     this script must be updated to the new location/format.
#   - BASE: an unreadable base pin (file absent or ARG unparseable — e.g.
#     the PR that relocates the pin) is treated as a bump, so the legs are
#     required rather than skipped.
fail=0
head_pin() { # $1 file, $2 ARG name
  local v
  if ! git cat-file -e "$HEAD:$1" 2>/dev/null; then
    echo "::error title=pin-bump gate::$1 is absent at $HEAD — the $2 pin moved; update scripts/pin-bump-gate.sh to its new path" >&2
    fail=1
    return
  fi
  v="$(pin_of "$HEAD" "$1" "$2")"
  if [ -z "$v" ]; then
    echo "::error title=pin-bump gate::$1 at $HEAD has no line matching '^ARG $2=[0-9.]+' — the pin format changed; update scripts/pin-bump-gate.sh" >&2
    fail=1
    return
  fi
  echo "$v"
}

oc_old="$(pin_of "$BASE" runtimes/opencode/Dockerfile OPENCODE_VERSION)"
oc_new="$(head_pin runtimes/opencode/Dockerfile OPENCODE_VERSION)" || true
pi_old="$(pin_of "$BASE" runtimes/pi/Dockerfile PI_VERSION)"
pi_new="$(head_pin runtimes/pi/Dockerfile PI_VERSION)" || true
# head_pin runs in a subshell, so its fail=1 is lost: re-derive it.
[ -n "$oc_new" ] && [ -n "$pi_new" ] || fail=1
echo "opencode pin: base=${oc_old:-unreadable} head=${oc_new:-unreadable}"
echo "pi pin:       base=${pi_old:-unreadable} head=${pi_new:-unreadable}"

# A readable head pin that differs from the base — including an unreadable
# base — is a bump.
changed() { [ -n "$2" ] && [ "$1" != "$2" ]; }

require() { # $1 job name, $2 result
  if [ "$2" != "success" ]; then
    echo "::error title=pin-bump gate::$1 is '${2:-missing}' — a harness pin bump needs it green (skipped or cancelled counts as not run)" >&2
    fail=1
  else
    echo "ok    $1: success"
  fi
}
fixtures() { # $1 dir, $2 label
  if ! git diff --name-only "$BASE...$HEAD" -- "$1" | grep -q .; then
    echo "::error title=pin-bump gate::$2 bumped without a fixture refresh under $1 (see $1REFRESH.md)" >&2
    fail=1
  else
    echo "ok    $2 fixtures refreshed under $1"
  fi
}

any=0
if changed "$oc_old" "$oc_new"; then
  any=1
  echo "opencode pin bump ${oc_old} -> ${oc_new}: requiring the real-binary legs"
  require origin-plugin-pin "${ORIGIN_PLUGIN_PIN_RESULT:-}"
  require malware-scan "${MALWARE_SCAN_RESULT:-}"
  fixtures pkg/agent/opencode/testdata/ OPENCODE_VERSION
fi
if changed "$pi_old" "$pi_new"; then
  any=1
  echo "pi pin bump ${pi_old} -> ${pi_new}: requiring the pi gates and the agentd real-binary legs"
  require test "${TEST_RESULT:-}"
  require lint "${LINT_RESULT:-}"
  require origin-plugin-pin "${ORIGIN_PLUGIN_PIN_RESULT:-}"
  require malware-scan "${MALWARE_SCAN_RESULT:-}"
  fixtures pkg/agent/pi/testdata/ PI_VERSION
fi

if [ "$any" = 0 ] && [ "$fail" = 0 ]; then
  echo "pin-bump gate: no harness pin change — nothing to require"
  exit 0
fi
if [ "$fail" != 0 ]; then
  echo "pin-bump gate: FAILED" >&2
  exit 1
fi
echo "pin-bump gate: ok"
