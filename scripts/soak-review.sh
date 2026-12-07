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
#   3. the stuck_turn escalation rate (the false-positive meter; nudge
#      denominator primary, the window's claim activity — board turn-ends
#      carrying a board advance, board_turn_advances_total — printed as
#      context)
#
# Counter semantics (review r2): per-pod per-metric monotonicity is checked
# across the two snapshots. A DECREASE is a process restart (Prometheus
# counters are monotonic within a process lifetime; the flip release itself
# restarts both api pods between the pre-flip baseline and the window start):
# the pod's delta is clamped at the post-reset value — the floor of the true
# increase, the pre-restart segment being unrecoverable — and the reset is
# reported LOUD, never a silently negative delta. Pods appearing/vanishing
# (api rollouts re-create replicas) are the same class: new pods contribute
# their full post-start values, loudly. When resets touch the wedge-class
# counters the M2 line carries the hard-gate caveat (a zero wedge delta over
# a reset window is undercount-prone, not a clean verdict). For clean
# full-window numbers, snapshot (re-baseline) AFTER pod restarts.
#
# Usage (from a workspace pod — direct pod-IP scrapes; the monitoring
# namespace is network-isolated from workspace pods):
#   scripts/soak-review.sh snapshot <label>   # record a counters snapshot
#   scripts/soak-review.sh review <from> <to> # diff two snapshots + metrics
#
# Snapshots land in reports/evidence/tsk-pristine-mosaic-puzzles/snapshots/.

set -euo pipefail

# SOAK_EVID_DIR: the evidence dir this run's snapshots land in (the
# #2203 re-soak runs with reports/evidence/tsk-salted-sturgeon-slogs;
# the default stays the lane-4 first soak's dir — the recorded history
# is never overwritten, only read).
EVID_DIR="${SOAK_EVID_DIR:-reports/evidence/tsk-pristine-mosaic-puzzles}"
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
    # per-pod counters: {pod: Counter({metric_key: value})} — the fleet
    # total is NOT the unit of comparison (a per-pod counter reset must be
    # attributable to its pod, never averaged into a silent fleet delta).
    pods, cur = {}, None
    for line in open(path):
        line = line.strip()
        if line.startswith("## api pod "):
            cur = line.split()[-1]
            pods.setdefault(cur, Counter())
        elif line.startswith("#") or not line:
            continue
        else:
            m = re.match(r'^(board_[a-z0-9_]+)(\{[^}]*\})? (\d+(?:\.\d+)?)$', line)
            if m and cur is not None:
                pods[cur][m.group(1) + (m.group(2) or "")] = float(m.group(3))
    return pods

def deltas(a, b):
    # Per-pod per-metric delta with Prometheus counter-reset semantics.
    # A counter that DECREASES between snapshots means its process
    # restarted (counters are monotonic within a process lifetime): the
    # pod's delta is CLAMPED at the post-reset value — the floor of the
    # true increase (the pre-restart segment is unrecoverable) — and the
    # reset is reported LOUD. Pods that vanish/appear (an api rollout
    # re-creates replicas) are the same class: new pods contribute their
    # full post-start values, loudly; vanished pods contribute 0.
    acc, resets, vanished, appeared = Counter(), [], [], []
    for pod in sorted(set(a) | set(b)):
        pa, pb = a.get(pod), b.get(pod)
        if pb is None:
            vanished.append(pod)
            continue
        if pa is None:
            appeared.append(pod)
            for key, post in pb.items():
                acc[key] += post
            continue
        for key in sorted(set(pa) | set(pb)):
            pre, post = pa.get(key, 0.0), pb.get(key, 0.0)
            if post < pre:
                resets.append((pod, key, pre, post))
                acc[key] += post  # clamped at the post-reset value
            else:
                acc[key] += post - pre
    return acc, resets, vanished, appeared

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

a = parse(sys.argv[1])
b = parse(sys.argv[2])
acc, resets, vanished, appeared = deltas(a, b)

def delta(metric, **labels):
    return get(acc, metric, **labels)

# The loud reset block — resets are never silent. Day one of the flip (the
# release restarts both api pods between the baseline and the window start)
# and every later rollout render this block; clamped metrics undercount
# their pre-restart segments by construction.
if resets or vanished or appeared:
    for pod, key, pre, post in resets:
        print(f"!! counter reset detected for pod {pod}: {key} {pre:.0f} -> {post:.0f} "
              f"— pod's delta clamped at the post-reset value (the pre-restart segment is unrecoverable)")
    for pod in vanished:
        print(f"!! pod {pod} left the window (endpoint gone/renamed — its counters contribute 0 to this window; a successor pod's post-start values carry the rest)")
    for pod in appeared:
        print(f"!! pod {pod} is new in this window (an api restart/rollout — all its counters are counted from their post-start values)")
    print(f"!! {len(resets)} counter reset(s), {len(vanished)} vanished, {len(appeared)} new pod(s) "
          f"— clamped metrics undercount any pre-restart segment; for clean full-window numbers re-snapshot (baseline) AFTER pod restarts")

ev = delta("board_due_marks_total", trigger="event")
pr = delta("board_due_marks_total", trigger="presence")
sw = delta("board_due_marks_total", trigger="sweep_lapse")
fast = ev + pr
total = fast + sw
share = (100.0 * fast / total) if total else 0.0
wedges = delta("board_ladder_wedges_total")
v3_wedges = delta("board_ladder_v3_wedges_total") if any(k.startswith("board_ladder_v3_wedges_total") for pod in b for k in b[pod]) else 0
stuck = delta("board_ladder_v3_escalations_total", origin="stuck_turn")
stale = delta("board_ladder_v3_escalations_total", origin="stale_presence")
escal_total = delta("board_ladder_v3_escalations_total")
defers = delta("board_ladder_v3_defers_total")
belt = delta("board_ladder_v3_defers_total", source="busy_belt")
nudges = delta("board_ladder_nudges_total")
reclaims = delta("board_lease_renewals_total")
advances = delta("board_turn_advances_total")

print(f"due_marks deltas: event={ev:.0f} presence={pr:.0f} sweep_lapse={sw:.0f}")
print(f"M1  event|presence share: {fast:.0f}/{total:.0f} = {share:.1f}%  (target >= 90%)")
m2 = (f"M2  wedges delta={wedges:.0f} (v3 wedge arm: {v3_wedges:.0f}); "
      f"escalations: stuck_turn={stuck:.0f} stale_presence={stale:.0f} (total {escal_total:.0f}); "
      f"defers={defers:.0f} (busy_belt={belt:.0f})")
# The hard gate must never read clean off a reset-corrupted window: a wedge
# that landed in a pod's pre-restart segment is exactly the false zero the
# owner go/no-go could mistake for a pass.
if any(k.startswith(("board_ladder_wedges_total", "board_ladder_v3_wedges_total", "board_ladder_v3_escalations_total")) for _, k, _, _ in resets) or appeared:
    m2 += ("  [COUNTER RESETS TOUCHED WEDGE-CLASS COUNTERS — a zero wedge delta over "
           "this window is undercount-prone, NOT a clean hard-gate verdict; re-baseline after the restart]")
print(m2)
rate = (100.0 * stuck / nudges) if nudges else 0.0
claim_rate = (100.0 * stuck / advances) if advances else 0.0
print(f"M3  stuck_turn escalation rate: {stuck:.0f}/{nudges:.0f} nudges = {rate:.1f}% "
      f"(claim activity: {advances:.0f} board-advancing turn-ends => {claim_rate:.1f}% per advance; "
      f"renewals={reclaims:.0f}) — the false-positive meter, nudge denominator; "
      f"per-escalation dispositions read from board_events (the audit rows)")
EOF
}

case "${1:-}" in
	snapshot) shift; scrape "${1:?snapshot label required}" ;;
	review) shift; review "${1:?from-label}" "${2:?to-label}" ;;
	*) echo "usage: $0 snapshot <label> | review <from> <to>" >&2; exit 2 ;;
esac
