# Worklog: L3 kind lane K5 and K11 fixed, sidecar lane fully green

**Date:** 2026-12-28
**Session:** fix the two L3 kind checks (K5 child-pid parse, K11 sidecar-restart guard) still failing after #2620's harness port
**Status:** Complete (PR #2629, on main; the lane evidence below ran on a branch that also carried #2620, which the lane needs to get through setup)

---

## Objective

`docs/runbooks/sidecar-flip.md` gates the sidecar flip on K1–K13 green, K11 named explicitly. After #2620 the lane reached the checks, and two still failed on both #2620 and main (runs 52202087170, 52202089585): K5 `could not read child pid over the socket` and K11 `restarts=1 current-bootstrap-lines=1 previous=3`. Decide harness bug or product bug for each, then fix without weakening either check.

## Findings (validated)

### K5: harness bug
- `socket_json` read the reply with `head -c 400`. The logged reply was a valid object cut at 400 bytes (`"child_pid":32,...,"spawned_rev":"e3b0c…`). jq failed on the truncated JSON, and `// 0` turned that into pid 0.
- The server writes one JSON reply per connection and closes (`control_socket.go`, `json.NewEncoder(conn).Encode(resp)` then a deferred `conn.Close()`). Reading to EOF is correct, so the cap is now 64 KiB, which only bounds a misbehaving peer.
- The K5 assertions are unchanged (kill -9 → different pid → `crash`/`oom` marker).

### K11: harness stale against an intentional product change, not a flip blocker
- K11 asserted zero `bootstrap:` lines after a sidecar restart. That was the step-1 "skip the API once any batch exists" guard.
- US-70.2 replaced that guard on purpose (`sidecar_boot.go` header: "superseding the old restart guard"). Every boot now makes a CONDITIONAL pull. With a prior batch on disk, `runBootstrapCommand` makes exactly one attempt (`hasPriorBatch` breaks the retry loop) and keeps last-good on failure. `TestRunBootstrapCommand_LastGoodBatchSkipsRetry` pins this.
- The observed counts match the design: first boot 3 lines (2 retries + degrade to `[]`), restart 1 line (one attempt, keep last-good). The `[]` from the first boot counts as a prior batch (`readPriorBatch`: non-empty, not an envelope → exists=true).
- K11 now asserts the current contract, which is stricter on the batch than before. On restart it requires 0 retry lines, exactly 1 outcome line, that outcome is a last-good keep or a 304, `rt/secrets.json` inode+mtime unchanged across the restart, and the first boot showed the fetch. The stat runs from the workspace container because the agentd image is `FROM scratch` and has no `stat`.

### Product defect found on the way (fixed)
- The bootstrap failure line printed the constant budget: `after %d attempts` with `bootstrapFetchAttempts`. A one-attempt restart therefore logged "after 3 attempts", which reads as a retry loop to an operator and to K11. It now reports the attempts actually made. `TestRunBootstrapCommand_FailureLineReportsActualAttempts` fails on the old code (`"after 3 attempts…" does not contain "after 1 attempt(s)"`).

### Noticed, out of scope
- K3's `MODE_ENV` stat runs in the `agentd` container (`FROM scratch`, no `stat`), so it always reads `absent`, which K3 accepts. The secrets-env mode is therefore never checked. Left for a follow-up.

## Verification
- `go test ./cmd/workspace-agentd -run TestRunBootstrapCommand` and `go test ./scripts -run US2Kind`: pass.
- L3 lane run 52208242321 (a8240b52f): K1–K15 and K15-rollback all PASS. K5 `child 30 → 119 respawned; crash marker recorded`. K11 `restart pull: 1 attempt, 0 retries, last-good kept (batch 33 1798427310 unchanged); first boot=3 lines`.
