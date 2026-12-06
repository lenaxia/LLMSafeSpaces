#!/usr/bin/env bash
# soak-review.sh — design 0073 §11 lane 4's #2100-pattern review instrument
# (story tsk-pristine-mosaic-puzzles).
#
# Scrapes BOTH llmsafespaces-api replicas' /metrics for the board counters,
# snapshots board_health via the platform surface, and computes the design's
# three soak metrics against the pre-flip baseline:
#
#   1. due_marks_total{trigger=event|presence} share of ladder entries (≥90%)
#   2. false-wedge escalations (target ZERO — every wedge triaged against the
#      defers/escalations counters)
#   3. the stuck_turn escalation rate (the false-positive meter, with the
#      claim-activity denominator)
#
# Usage (from a workspace pod — direct pod-IP scrapes; the monitoring
# namespace is network-isolated from workspace pods):
#   scripts/soak-review.sh snapshot <label>   # record a counters snapshot
#   scripts/soak-review.sh review <from> <to> # diff two snapshots + metrics
#
# Snapshots land in reports/evidence/tsk-pristine-mosaic-puzzles/snapshots/.

set -euo pipefail

EVID_DIR="reports/evidence/tsk-pristine-mosaic-puzzles"
SNAP_DIR="$EVID_DIR/snapshots"
mkdir -p "$SNAP_DIR"

api_pods() {
	# Resolve both api replicas (the service VIP load-balances a single
	# pod per scrape; the counters are per-process). kubectl when
	# available; else the recorded pod-ips.txt (refresh it after an api
	# rollout — `kubectl get pods -n llmsafespaces -l
	# app.kubernetes.io/component=api -o wide`).
	if command -v kubectl >/dev/null 2>&1; then
		kubectl get endpoints llmsafespaces-api -n llmsafespaces -o json 2>/dev/null \
			| python3 -c 'import json,sys
d = json.load(sys.stdin)
for s in d.get("subsets", []):
    for a in s.get("addresses", []):
        print(a["ip"])' || true
	fi
}

scrape() {
	local ts label
	ts="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	label="${1:?label}"
	local out
	out="$SNAP_DIR/${label}.txt"
	: > "$out"
	echo "# snapshot $label @ $ts" >> "$out"
	local ips
	ips="$(api_pods)"
	if [ -z "$ips" ]; then
		# kubectl-free fallback: the known replica IPs (refresh via
		# `kubectl get pods -n llmsafespaces -l app.kubernetes.io/component=api -o wide`).
		ips="$(grep -rhoE '10\.[0-9]+\.[0-9]+\.[0-9]+' "$SNAP_DIR/pod-ips.txt" 2>/dev/null || true)"
	fi
	for ip in $ips; do
		echo "## api pod $ip" >> "$out"
		curl -s -m 10 "http://${ip}:8080/metrics" 2>/dev/null \
			| grep -E "^board_" | grep -v "^#" >> "$out" || true
	done
	echo "wrote $out ($(wc -l < "$out") lines)"
}

review() {
	local from to
	from="${1:?from-label}"; to="${2:?to-label}"
	python3 - "$SNAP_DIR/$from.txt" "$SNAP_DIR/$to.txt" <<'EOF'
import sys, re
from collections import Counter

def parse(path):
    pods, cur, out = [], None, {}
    for line in open(path):
        line = line.strip()
        if line.startswith("## api pod "):
            cur = line.split()[-1]; pods.append(cur); out.setdefault(cur, Counter())
        elif line.startswith("#") or not line:
            continue
        else:
            m = re.match(r'^(board_[a-z0-9_]+)(\{[^}]*\})? (\d+(?:\.\d+)?)$', line)
            if m and cur:
                out[cur][m.group(1) + (m.group(2) or "")] = float(m.group(3))
    tot = Counter()
    for p in out:
        for k, v in out[p].items():
            tot[k] += v
    return pods, tot

def get(tot, name, **labels):
    keys = []
    for k, v in tot.items():
        if not k.startswith(name):
            continue
        if "{" in k:
            metric, lbl = k.split("{", 1)
            lbl = "{" + lbl
            if all(f'{lk}="{lv}"' in lbl for lk, lv in labels.items()):
                keys.append((k, v))
        elif not labels:
            keys.append((k, v))
    return sum(v for _, v in keys)

_, a = parse(sys.argv[1])
_, b = parse(sys.argv[2])

def delta(metric, **labels):
    return get(b, metric, **labels) - get(a, metric, **labels)

ev = delta("board_due_marks_total", trigger="event")
pr = delta("board_due_marks_total", trigger="presence")
sw = delta("board_due_marks_total", trigger="sweep_lapse")
fast = ev + pr
total = fast + sw
share = (100.0 * fast / total) if total else 0.0
wedges = delta("board_ladder_wedges_total")
v3_wedges = delta("board_ladder_v3_wedges_total") if any(k.startswith("board_ladder_v3_wedges_total") for k in b) else 0
stuck = delta("board_ladder_v3_escalations_total", origin="stuck_turn")
stale = delta("board_ladder_v3_escalations_total", origin="stale_presence")
escal_total = delta("board_ladder_v3_escalations_total")
defers = delta("board_ladder_v3_defers_total")
belt = delta("board_ladder_v3_defers_total", source="busy_belt")
nudges = delta("board_ladder_nudges_total")
reclaims = delta("board_lease_renewals_total")

print(f"due_marks deltas: event={ev:.0f} presence={pr:.0f} sweep_lapse={sw:.0f}")
print(f"M1  event|presence share: {fast:.0f}/{total:.0f} = {share:.1f}%  (target >= 90%)")
print(f"M2  wedges delta={wedges:.0f} (v3 wedge arm: {v3_wedges:.0f}); "
      f"escalations: stuck_turn={stuck:.0f} stale_presence={stale:.0f} (total {escal_total:.0f}); "
      f"defers={defers:.0f} (busy_belt={belt:.0f})")
rate = (100.0 * stuck / nudges) if nudges else 0.0
print(f"M3  stuck_turn escalation rate: {stuck:.0f}/{nudges:.0f} nudges = {rate:.1f}% "
      f"(renewals={reclaims:.0f}) — the false-positive meter; per-escalation "
      f"dispositions read from board_events (the audit rows)")
EOF
}

case "${1:-}" in
	snapshot) shift; scrape "${1:?snapshot label required}" ;;
	review) shift; review "${1:?from-label}" "${2:?to-label}" ;;
	*) echo "usage: $0 snapshot <label> | review <from> <to>" >&2; exit 2 ;;
esac
