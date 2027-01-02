#!/usr/bin/env bash
# model_stamp_order_mutation_matrix.sh — the born-red proof for the
# spawn's charter-after-verification order (tsk-rugged-railroad-wounds).
# Each row builds agentd with the charter NOT waiting on the model-stamp
# verification, runs the ordering pins COUNT times (default 20), and
# expects every run RED. A green run means the pin does not guard the
# order. M4 re-introduces the root cause (the detached charter resolving
# the harness lazily instead of riding the verified seam client).
#
# A run counts RED only when its log carries a pin ASSERTION failure
# (`--- FAIL: TestPin_MS_`). A run that fails any other way (the mutant
# does not build, an infra flake, a timeout) is recorded as "failed
# without a pin assertion" and fails the matrix: a build error is not
# evidence that the pins guard the order. Every run keeps its own log
# under LOG_DIR/<id>-<n>.log for a human spot-check.
#
# Usage: scripts/model_stamp_order_mutation_matrix.sh [COUNT]
# Env:   MUT_LOG_DIR (default /tmp/model-stamp-order-mut)
set -u
cd "$(dirname "$0")/.."

COUNT="${1:-20}"
SRC=cmd/workspace-agentd/workflow_execute.go
PINS='TestPin_MS_V2Generation_FreshSpawnStampVerification|TestPin_MS_DetachedCharter_RidesTheVerifiedHarness'
LOG_DIR="${MUT_LOG_DIR:-/tmp/model-stamp-order-mut}"
FAILURES="$LOG_DIR/failures.log"

if ! git diff --quiet -- "$SRC"; then
  echo "REFUSING: $SRC is dirty and the matrix reverts it."
  exit 1
fi

mkdir -p "$LOG_DIR"
rm -f "$LOG_DIR"/*.log
: > "$FAILURES"

# row ID DESCRIPTION PYTHON_MUTATION
row() {
  local id="$1" desc="$2" mut="$3"
  python3 -c "$mut" || { echo "MUTATION $id DID NOT APPLY" >> "$FAILURES"; git checkout -- "$SRC"; return; }
  local red=0 green=0 other=0 n log
  for n in $(seq 1 "$COUNT"); do
    log="$LOG_DIR/$id-$n.log"
    if go test ./cmd/workspace-agentd -run "$PINS" -count=1 -race -timeout 300s >"$log" 2>&1; then
      green=$((green + 1))
    elif grep -q -- '--- FAIL: TestPin_MS_' "$log"; then
      red=$((red + 1))
    else
      other=$((other + 1))
    fi
  done
  git checkout -- "$SRC"
  if [ "$green" -eq 0 ] && [ "$other" -eq 0 ]; then
    printf "| %-3s | %-64s | RED %d/%d |\n" "$id" "$desc" "$red" "$COUNT"
    return
  fi
  if [ "$green" -gt 0 ]; then
    printf "| %-3s | %-64s | GREEN %d/%d — GUARD HOLE |\n" "$id" "$desc" "$green" "$COUNT"
    echo "MUTATION $id went green $green/$COUNT" >> "$FAILURES"
  fi
  if [ "$other" -gt 0 ]; then
    printf "| %-3s | %-64s | NO ASSERTION %d/%d — NOT EVIDENCE |\n" "$id" "$desc" "$other" "$COUNT"
    echo "MUTATION $id failed without a pin assertion $other/$COUNT (build error or flake; see $LOG_DIR/$id-*.log)" >> "$FAILURES"
  fi
}

LAUNCH='		startBoardWorkerCharter(spawnSeam, sessionID, data.Agent, prompt, req.WorkflowID, req.NodeID, req.RunID)\n'

echo "| id  | mutation (the charter does not wait on the verification)         | verdict |"
echo "| --- | ---------------------------------------------------------------- | ------- |"

row M1 "charter launched before the model apply" "
p='$SRC'; s=open(p).read(); L='$LAUNCH'.encode().decode('unicode_escape')
assert s.count(L)==1; s=s.replace(L,'')
a='	if data.Model != \"\" {\n		code, detail := applyAgentNodeModel('
assert s.count(a)==1
s=s.replace(a,'	if req.NodeID == \"board-worker\" {\n'+L+'	}\n'+a)
open(p,'w').write(s)"

row M2 "charter launched between the apply and the verification" "
p='$SRC'; s=open(p).read(); L='$LAUNCH'.encode().decode('unicode_escape')
assert s.count(L)==1; s=s.replace(L,'')
a='		if code == \"\" {\n			code, detail = verifyAgentNodeModelStamp('
assert s.count(a)==1
s=s.replace(a,'		if req.NodeID == \"board-worker\" {\n'+L+'		}\n'+a)
open(p,'w').write(s)"

row M3 "a failed verification still charters" "
p='$SRC'; s=open(p).read(); L='$LAUNCH'.encode().decode('unicode_escape')
a='				writeWorkflowErrorSession(w, http.StatusOK, code, detail, sessionID, \"\")\n				return\n'
assert s.count(a)==1
s=s.replace(a,L.replace('\t\t','\t\t\t\t',1)+a)
open(p,'w').write(s)"

row M4 "the detached charter re-resolves the harness at goroutine start" "
p='$SRC'; s=open(p).read()
a='_, err := seam.SessionSendAgent(ctx, sessionID, prompt, agentName, dedupeKey)'
assert s.count(a)==1
s=s.replace(a,'_, err := seamClientWithPassword(testAuthPassword).SessionSendAgent(ctx, sessionID, prompt, agentName, dedupeKey)')
open(p,'w').write(s)"

if [ -s "$FAILURES" ]; then
  cat "$FAILURES"
  exit 1
fi
