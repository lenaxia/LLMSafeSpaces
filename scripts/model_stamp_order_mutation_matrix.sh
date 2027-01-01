#!/usr/bin/env bash
# model_stamp_order_mutation_matrix.sh — the born-red proof for the
# spawn's charter-after-verification order (tsk-rugged-railroad-wounds).
# Each row builds agentd with the charter NOT waiting on the model-stamp
# verification, runs the ordering pins COUNT times (default 20), and
# expects every run RED. A green run means the pin does not guard the
# order. M4 re-introduces the root cause (the detached charter resolving
# the harness lazily instead of riding the verified seam client).
#
# Usage: scripts/model_stamp_order_mutation_matrix.sh [COUNT]
set -u
cd "$(dirname "$0")/.."

COUNT="${1:-20}"
SRC=cmd/workspace-agentd/workflow_execute.go
PINS='TestPin_MS_V2Generation_FreshSpawnStampVerification|TestPin_MS_DetachedCharter_RidesTheVerifiedHarness'

if ! git diff --quiet -- "$SRC"; then
  echo "REFUSING: $SRC is dirty and the matrix reverts it."
  exit 1
fi

: > /tmp/model-stamp-order-mut-failures.log

# row ID DESCRIPTION PYTHON_MUTATION
row() {
  local id="$1" desc="$2" mut="$3"
  python3 -c "$mut" || { echo "MUTATION $id DID NOT APPLY" >> /tmp/model-stamp-order-mut-failures.log; git checkout -- "$SRC"; return; }
  local red=0 green=0
  for _ in $(seq 1 "$COUNT"); do
    if go test ./cmd/workspace-agentd -run "$PINS" -count=1 -race -timeout 300s >/tmp/model-stamp-order-mut.log 2>&1; then
      green=$((green + 1))
    else
      red=$((red + 1))
    fi
  done
  git checkout -- "$SRC"
  if [ "$green" -eq 0 ]; then
    printf "| %-3s | %-64s | RED %d/%d |\n" "$id" "$desc" "$red" "$COUNT"
  else
    printf "| %-3s | %-64s | GREEN %d/%d — GUARD HOLE |\n" "$id" "$desc" "$green" "$COUNT"
    echo "MUTATION $id went green $green/$COUNT" >> /tmp/model-stamp-order-mut-failures.log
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

if [ -s /tmp/model-stamp-order-mut-failures.log ]; then
  cat /tmp/model-stamp-order-mut-failures.log
  exit 1
fi
