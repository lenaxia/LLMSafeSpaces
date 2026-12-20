# Worklog: the rev-2 real-LLM shakeout's four findings fixed + the review rounds (PR #2424)

The 2026-12-19 pi real-LLM shakeout surfaced four findings against the
harness/rev-2 surfaces; PR #2424 (`feat/rev2-harness-suites`) carries
the fixes. This worklog records the fixes, their born-red evidence, the
AI review rounds, and the first-hand re-verifications.

## The shakeout's four findings and the fixes

- **F2 — the pi adapter's empty-settle defect.** pi's assistant replies
  carry their text in Parts (`translateAssistantMessage` builds
  `session.AssistantMessage(id, parts, …)` — `Message.Text` stays empty
  by construction), but the seam read was `Text: last.Text` with no
  parts fallback: EVERY pi reply settled as an empty SendResult. Fixed
  by the parts-join fallback plus `seamSettleVerdict`'s typed
  no-response decision table (aborted / stream-end-without-settle /
  completed-empty all fail typed — never a silent `&agent.SendResult{}`,
  nil). Pins: `seamclient_sendresult_pins_test.go` (born-red against the
  w2-c3 get_entries capture's shape).
- **F1 — the statusprop matrix's cap handling.** The matrix drove its
  session legs without releasing them at leg end, so the pi fleet cap
  collided with the matrix: later legs starved (the cap-vs-matrix
  conflict). Fixed by the legFleetJanitor hook — each matrix leg
  releases its session at leg end (deferred inside the `t.Run`
  closure), the release is typed, never silent. statusprop re-run:
  15/15 green.
- **F3 — the ABI projection's ingestion gap.** Delivery-addressed
  sessions minted by the bridge never reached the projection's session
  set (the Deliver path registered nothing), so subscribe-time
  snapshots rendered the sessions UNKNOWN-absent. Fixed by
  `Authority.RegisterDeliverySession` + the Deliver-path wiring on both
  legs (the piAuthoritySeam and the sessionstate store reader), SILENT
  by design (no harness-attested truth: no seq consumed, no frame
  emitted — the boot rule's posture), idempotent under the authority
  mutex. Pins: `delivery_registration_f3_test.go`.
- **F4 — the store-reader degradation.** The sessionstate store reader's
  evidence reads degraded to nothing when the wire surface was
  unavailable; the fix rides the file-scan reads (the honest
  degradation the boot rule names) and pins the discipline at the wire
  level.

## The review rounds (AI reviewer, github-actions[bot])

- **Round 1 (head 865af91a0) — CHANGES_REQUESTED, 3 findings + 1
  advisory.** All four verified first-hand against the code before
  acting:
  1. **[test-integrity]** the compaction suite's typed-refusal
     `t.Skipf` preempted `rep.Red()` — a refusal run whose
     non-completion arms red (coherence probe failure, events tear)
     green-skipped with the red hidden. Fixed: `realLegEntryRefusal`
     (the entry's red-first decision — the skip is withheld while any
     red stands; the skip message's "the other arms held" is enforced
     by the empty red set, not asserted), the scripted pin
     `TestCompactionRefusalKeepsOtherArmsRed` (floor-refusal + failing
     continuation → the red lands AND the skip is withheld; the clean
     refusal still skips), and the fake's `withProbeFailure` script.
  2. **[robustness]** `piBridgeStatusSource` rode `http.DefaultClient`
     (no timeout, no context) while hardcoding "opencode" over
     `agentd.AuthUsername`. Fixed: a 5s-timeout client,
     `http.NewRequestWithContext` riding the calling arm's ctx (the
     `WithSeamStatusProvider`/`statusFn` signature now carries
     `context.Context` through `GetSessionStatuses`, the production
     wiring included), and the shared `agentd.AuthUsername` constant.
  3. **[robustness]** the seam's `dispositionHandled` arm returned a
     bare `&agent.SendResult{}, nil` — the surviving silent-empty this
     PR's own "never silence" comments claimed retired. Fixed: the
     verdict rides the adapter's `handledMessage` posture (the
     pi-handled marker text + id surface), pin
     `TestSeamClient_SessionSend_HandledVerdictNeverSilent` (fixture
     disposition "handled" → the result carries the marker, never a
     bare empty).
  4. **[style]** the mandatory worklog was missing — this entry.
- **Round 0 (pre-review maintenance).** main advanced 33 commits while
  the branch was parked (`e77e3bd87` pi password-memo, `ef6087938`
  coverage closure). Merged origin/main: the one content conflict
  (`tests/harness/compaction/fake.go`) resolved as a field union (this
  PR's `floorRefusal` + main's `silentAbandon`/`halfRecord`); main's
  `restart_test.go` added cleanly. Build/vet clean; `go test -short`
  green for pkg/agent/pi, compaction, statusprop at the merge head.
  Also caught at the merge head: two CI golangci findings (the
  completion runner's gocyclo overflow → split into
  `awaitPromiseVerdict` + `addCompletionPieceFindings`; the F3 doc
  comment glued into `Ingest`'s → un-glued).

## Evidence discipline

- All pins born-red where a class exists (the review round's pins
  carry their born-red shapes in the pin comments).
- `-race` clean on the touched packages.
- A SKIP is never a pass: every skip names what is missing (§5 rule 5);
  the refusal skip now PROVES the clean red set instead of claiming it.
