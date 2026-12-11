#!/usr/bin/env bash
# message_integrity_mutation_matrix.sh — the born-red proof: for every
# guard the message-integrity suite pins, break the guard, run the
# tests that pin it, and record RED. Every row must fail; a green row
# means the test does not actually guard what it claims.
#
# The matrix runs against the post-#2278 base (v0.44.39, #2278
# merged): the delivery marker is GONE from every write — the key
# rides the delivery's metadata (the admitter's messageID field and
# the DeliveryLedger record) — so the guards this matrix breaks are
# the pass-throughs, the metadata channels, and the interrupted/
# ordering surfaces the six pins + the reflection guard hold. The
# round-0 review's live-validated false positive (a serve-boundary
# strip eating a user's own trailing marker-grammar line) is M1/M2:
# re-inventing that strip must go RED on the trailing-grammar corpus
# texts, not silently eat user text in production.
#
# Every go test carries -timeout (the README's hard rule): a hung
# test fails the row instead of hanging the matrix.
set -u
cd "$(dirname "$0")/.."

if ! git diff --quiet; then
  echo "REFUSING: the worktree is dirty and the matrix reverts files it mutates."
  echo "Commit or stash first, then re-run."
  exit 1
fi

run_tests() {
  local pkgs="$1" pattern="$2"
  go test $pkgs -run "$pattern" -count=1 -timeout 300s >/tmp/mut-out.log 2>&1
  echo $?
}

record() {
  local id="$1" guard="$2" tests="$3" rc="$4"
  if [ "$rc" -ne 0 ]; then
    printf "| %-4s | %-56s | %-46s | RED  |\n" "$id" "$guard" "$tests"
  else
    printf "| %-4s | %-56s | %-46s | GREEN — GUARD HOLE! |\n" "$id" "$guard" "$tests"
    echo "MUTATION $id DID NOT GO RED" >> /tmp/mut-failures.log
  fi
}

revert() { git checkout -- "$@"; }

: > /tmp/mut-failures.log
echo "| id   | guard broken (the mutation)                                | the born-red pin                              | verdict |"
echo "| ---- | ------------------------------------------------------------ --------------------------------------------- | ------- |"

# M1 — a re-invented serve-boundary STRIP at the transcript's user
# arm (the round-0 review's false-positive shape: the strip cannot
# tell a user's own trailing marker-grammar line from plumbing).
python3 - <<'PYEOF'
p='pkg/agent/pi/translate.go'; s=open(p).read()
old="		return session.UserMessage(e.ID, msg.textContent(), msg.createdAt(e)), true"
new="""		ut := msg.textContent() // MUTANT M1: a re-invented serve-boundary strip
		if i := strings.LastIndex(ut, "\\n[lls-delivery-id: "); i >= 0 {
			ut = strings.TrimSuffix(ut[:i], "\\n")
		}
		return session.UserMessage(e.ID, ut, msg.createdAt(e)), true"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestMessageRoundTrip|TestOptimisticMatch")
record M1 "a re-invented trailing-marker strip at translateEntry" "pi: RoundTrip (trailing corpus + legacy)/OptimisticMatch" $rc
revert pkg/agent/pi/translate.go

# M2 — the same re-invented strip at the SSE timeline body (Arm B's
# surface; client_events.go carries no strings import, so the mutant
# strips by hand — the shape is the point, not the helper).
python3 - <<'PYEOF'
p='pkg/agent/pi/client_events.go'; s=open(p).read()
old="		m := session.UserMessage(tr.currentMsgID, msg.textContent(), msg.createdAt(nil))"
new="""		mt := msg.textContent() // MUTANT M2: a re-invented trailing-line strip
		if n := len(mt); n > 0 && mt[n-1] == ']' {
			for i := n - 1; i >= 0; i-- {
				if mt[i] == '\\n' {
					mt = mt[:i]
					break
				}
			}
		}
		m := session.UserMessage(tr.currentMsgID, mt, msg.createdAt(nil))"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestOptimisticMatch")
record M2 "a re-invented trailing-line strip at endMessage (the timeline)" "pi: OptimisticMatch (Arm B)" $rc
revert pkg/agent/pi/client_events.go

# M3 — the adapter's prompt purity (cmdPrompt appends a marker: the
# #2257 write shape reborn at the transport).
python3 - <<'PYEOF'
p='pkg/agent/pi/transport.go'; s=open(p).read()
old='cmd := map[string]any{"type": "prompt", "message": message}'
new='cmd := map[string]any{"type": "prompt", "message": message + "\\n\\n[lls-delivery-id: internal]"} // MUTANT M3'
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestPromptPurity")
record M3 "cmdPrompt pass-through (a marker appended to the wire prompt)" "pi: PromptPurity" $rc
revert pkg/agent/pi/transport.go

# M4 — the identity-stamp strip on served tool args.
python3 - <<'PYEOF'
p='pkg/agent/pi/translate.go'; s=open(p).read()
old="				Input: stripIdentityStampsJSON(blk.Arguments),"
new="				Input: blk.Arguments, // MUTANT M4"
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestMetadataIsolation|TestMessageTextPositionGuard")
record M4 "stripIdentityStampsJSON at the toolCall serve arm (#2030a)" "pi: MetadataIsolation/Guard" $rc
revert pkg/agent/pi/translate.go

# M5 — the stream's terminal error on child death (the clean kill).
python3 - <<'PYEOF'
p='pkg/agent/pi/adapter.go'; s=open(p).read()
old="""			if rec.Err != nil {
				e := session.Event{Type: session.EventError, Timestamp: time.Now().UTC(),
					SessionID: sessionID, Error: &session.Error{Code: "stream_error", Message: rec.Err.Error()}}
				select {
				case ch <- e:
				case <-ctx.Done():
				}
				return
			}"""
new="""			if rec.Err != nil {
				return // MUTANT M5: silent close — the orphaning shape
			}"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestKilledTurnRendersClean")
record M5 "Stream's rec.Err terminal event (the interrupted signal)" "pi: KilledTurnRendersClean (Arm A)" $rc
revert pkg/agent/pi/adapter.go

# M6 — the killed run's tool honesty (pending -> completed lie).
python3 - <<'PYEOF'
p='pkg/agent/pi/translate.go'; s=open(p).read()
old="				tool.State.Status = session.ToolStatusPending"
new="				tool.State.Status = session.ToolStatusCompleted // MUTANT M6"
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestKilledTurnRendersClean")
record M6 "the result-less toolCall stays pending (no orphaned completes)" "pi: KilledTurnRendersClean (Arm B)" $rc
revert pkg/agent/pi/translate.go

# M7 — the durable-tail classification (tool-loop tail read as clean).
python3 - <<'PYEOF'
p='pkg/agent/pi/turntail.go'; s=open(p).read()
old="""		case "toolResult", "bashExecution":
			return &TurnTail{
				SessionID:   sessionID,
				Interrupted: true,
				Kind:        TurnTailToolLoop,
				LastAt:      e.Message.createdAt(e),
			}"""
new="""		case "toolResult", "bashExecution":
			return &TurnTail{
				SessionID:   sessionID,
				Interrupted: false, // MUTANT M7
				Kind:        TurnTailToolLoop,
				LastAt:      e.Message.createdAt(e),
			}"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestKilledTurnRendersClean")
record M7 "classifyTurnTail's interrupted verdict for the tool-loop tail" "pi: KilledTurnRendersClean (Arm C)" $rc
revert pkg/agent/pi/turntail.go

# M8 — the broker's replay order (reversed ring walk).
python3 - <<'PYEOF'
p='api/internal/services/eventbroker/broker.go'; s=open(p).read()
old="			result = append(result, entry)"
new="			result = append([]ReplayEntry{entry}, result...) // MUTANT M8: newest-first"
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./api/internal/services/eventbroker" "TestSSEReplayOrdering")
record M8 "replayRing.sinceLocked publish-order replay (reversed)" "eventbroker: SSEReplayOrdering" $rc
revert api/internal/services/eventbroker/broker.go

# M9 — the history ring's delta placement (prepend instead of append).
python3 - <<'PYEOF'
p='pkg/agent/pi/history.go'; s=open(p).read()
old="fresh := &historyRing{cursor: last, leafID: leaf, msgs: append(append([]session.Message(nil), r.msgs...), translateLinear(d.Entries)...)}"
new="fresh := &historyRing{cursor: last, leafID: leaf, msgs: append(translateLinear(d.Entries), append([]session.Message(nil), r.msgs...)...)} // MUTANT M9"
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestSSEReplayOrdering")
record M9 "ringDelta appends the delta AFTER the window (prepended)" "pi: SSEReplayOrdering (warm path)" $rc
revert pkg/agent/pi/history.go

# M10 — the keyed oracle's metadata scan (pass 1 removed: the re-drive
# resolves by the newest same-text sibling instead of its own key).
python3 - <<'PYEOF'
p='cmd/workspace-agentd/sessionstate_pi_wiring.go'; s=open(p).read()
old="""	if rec, ok := deliveries.Lookup(sessionID, messageID); ok {
		floor := rec.At.Add(-piAdmitOracleSkew)
		for i := 0; i < len(msgs); i++ {
			if msgs[i].Type == session.MessageUser && msgs[i].Text == rec.Text && !msgs[i].CreatedAt.Before(floor) {
				return msgs[i].ID, nil // the keyed hit: this entry's own prior landing
			}
		}
	}"""
new="	_ = deliveries // MUTANT M10: the keyed metadata scan removed (pass 1)"
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./cmd/workspace-agentd" "TestPiRedeliveryResolvesByDeliveryKeyMetadata")
record M10 "piResolveAdmittedEntry's keyed metadata scan (the #2273 oracle)" "agentd: RedeliveryResolvesByDeliveryKeyMetadata" $rc
revert cmd/workspace-agentd/sessionstate_pi_wiring.go

# M11 — the API's first touch normalizes the text.
python3 - <<'PYEOF'
p='api/internal/handlers/proxy_handlers.go'; s=open(p).read()
old="""	var sb strings.Builder
	for _, p := range parsed.Parts {
		if p.Type == "text" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String(), nil"""
new="""	var sb strings.Builder
	for _, p := range parsed.Parts {
		if p.Type == "text" {
			sb.WriteString(strings.TrimSpace(p.Text)) // MUTANT M11: normalization
		}
	}
	return sb.String(), nil"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./api/internal/handlers" "TestPromptPurity")
record M11 "extractPromptText's byte-exact part concatenation (trimmed)" "handlers: PromptPurity" $rc
revert api/internal/handlers/proxy_handlers.go

# M12 — the outbox folds the dedupe key into the body.
python3 - <<'PYEOF'
p='api/internal/services/outbox/outbox.go'; s=open(p).read()
old='		Text:            text,'
new='		Text:            text + "\\n\\n[lls-delivery-id: " + clientMessageID + "]", // MUTANT M12'
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./api/internal/services/outbox" "TestOptimisticMatch|TestMetadataIsolation")
record M12 "Service.Accept stores the body as sent (key folded into text)" "outbox: OptimisticMatch/MetadataIsolation" $rc
revert api/internal/services/outbox/outbox.go

# M13 — a future field joins the contract unclassified.
python3 - <<'PYEOF'
p='pkg/session/contract_gen.go'; s=open(p).read()
old="""type Message struct {
	ID        string      `json:"id"`"""
new="""type Message struct {
	ID           string `json:"id"`
	DeliveryNote string `json:"deliveryNote,omitempty"` // MUTANT M13: a future field"""
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestMessageTextPositionGuard")
record M13 "the contract inventory (an unclassified new field)" "pi: MessageTextPositionGuard (LEG 1)" $rc
revert pkg/session/contract_gen.go

# M14 — the admitter re-embeds the marker in the prompt it sends (the
# #2257 write shape reborn at the write boundary — the class's only
# entry point, closed by #2278's metadata ruling).
python3 - <<'PYEOF'
p='cmd/workspace-agentd/sessionstate_pi_wiring.go'; s=open(p).read()
old='	msg, err := a.seam.adapter.Send(ctx, "", "", sessionID, base, opts)'
new='	msg, err := a.seam.adapter.Send(ctx, "", "", sessionID, base+"\\n\\n[lls-delivery-id: "+messageID+"]", opts) // MUTANT M14'
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./cmd/workspace-agentd" "TestPiAdmissionTextSurfacesAreBare")
record M14 "the admitter's write carries the bare text (marker re-embedded)" "agentd: AdmissionTextSurfacesAreBare" $rc
revert cmd/workspace-agentd/sessionstate_pi_wiring.go

# M15 — the ledger record folds the key into the record's text field.
python3 - <<'PYEOF'
p='pkg/agent/pi/deliverykey.go'; s=open(p).read()
old='	rec := DeliveryRecord{DeliveryKey: deliveryKey, Text: text, At: at.UTC()}'
new='	rec := DeliveryRecord{DeliveryKey: deliveryKey, Text: text + "\\n\\n[lls-delivery-id: " + deliveryKey + "]", At: at.UTC()} // MUTANT M15'
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestMetadataIsolation")
record M15 "DeliveryLedger.Record keeps key and text in separate fields" "pi: MetadataIsolation (Channel 1)" $rc
revert pkg/agent/pi/deliverykey.go

# M16 — the served body is re-ANNOTATED at the transcript surface (the
# add direction: the serve boundary is byte-exact BOTH ways).
python3 - <<'PYEOF'
p='pkg/agent/pi/translate.go'; s=open(p).read()
old="		return session.UserMessage(e.ID, msg.textContent(), msg.createdAt(e)), true"
new='		return session.UserMessage(e.ID, msg.textContent()+"\\n\\n[lls-delivery-id: msg_m16_served]", msg.createdAt(e)), true // MUTANT M16'
assert old in s
open(p,'w').write(s.replace(old,new))
PYEOF
rc=$(run_tests "./pkg/agent/pi" "TestMessageRoundTrip|TestOptimisticMatch|TestMessageTextPositionGuard")
record M16 "the serve boundary adds nothing (marker appended on serve)" "pi: RoundTrip/OptimisticMatch/Guard" $rc
revert pkg/agent/pi/translate.go

echo
if [ -s /tmp/mut-failures.log ]; then
  echo "MUTATION HOLES:"; cat /tmp/mut-failures.log; exit 1
fi
echo "ALL 16 MUTATIONS WENT RED — the suite guards the class."
