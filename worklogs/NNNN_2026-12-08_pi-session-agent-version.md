# Worklog: session_metadata renders agent_version from the supervisor's --version probe for pi sessions

**Date:** 2026-12-08
**Session:** Story 3 of the pi-context-limit-parity epic (`tsk-superb-okra-triumphs`) — the epic's parity outcome completes: model + context_limit + agent_version all render for pi sessions.
**Status:** Complete

---

## Objective

`session_metadata`'s aggregate output sets `agent_version` from `sessions[0].Version` (`cmd/workspace-agentd/mcp_tools.go`). The opencode arm's `/session` rows always carry a live `version`; the pi arm's rows come from the persisted-`.jsonl` file scan, which never sets `Version` — so every pi pod rendered `agent_version: ""`.

The supervisor already knows the answer: `supervise-pi` probes the pinned pi binary's `--version` once at boot (`cmd/workspace-agentd/pi_supervisor.go probePiVersion`, bounded, non-fatal) and serves it on every `HarnessStatus()` snapshot (`harnessStatusSnapshot.AgentVersion` — "empty = unreported"). The task: thread that probed value into the session_metadata output when `sessions[0].Version` is empty, with precedence — a real session Version always wins; a missing probe stays empty, never a placeholder.

---

## Work Completed

### The seam: the busy truth's twin (`cmd/workspace-agentd/seam_client.go`)

The existing seam that carries harness-status-derived truth from the supervisor to the MCP surface is the package-level injection pair installed at `wirePiSidecarAuthority` (`sidecar_pi.go`) and read per call (`setSeamPiBusyStatuses`/`seamPiBusyStatuses`). The version rides the exact same mechanism — no new client option, no `pkg/agent/pi` change, no new wire surface:

- `seamPiAgentVersionFn` + `setSeamPiAgentVersion` / `seamPiAgentVersion()` (seam_client.go): nil-safe accessor trio mirroring the busy pair. Empty when nothing is installed (opencode pods — never wired), when no poll ever succeeded, or when the boot probe itself failed.

### The wiring (`cmd/workspace-agentd/sidecar_pi.go`)

`wirePiSidecarAuthority` installs the source right next to `setSeamPiBusyStatuses(piBusy)` — same harness-status store, same poll cycle:

```
supervisor boot probe → HarnessStatus() → control socket `harness_status`
  → sidecar poller (harnessStatusStore) → seamPiAgentVersion()
  → session_metadata render (fallback only)
```

The install is unconditional (before the authority construction), same resilience posture as the busy truth.

### The render (`cmd/workspace-agentd/mcp_tools.go`)

```go
version := ""
if len(sessions) > 0 {
    version = sessions[0].Version
    if version == "" {
        version = seamPiAgentVersion()
    }
}
```

Precedence is enforced at the single point both values meet: the row's own Version wins; the probe fills only an empty row Version; no rows → `""` exactly as before (byte-identical on both harnesses); missing probe → `""` — unreported, never a guess.

### Tests (all three precedence cases, born-red mutation-verified)

- `TestMCPSessionMetadata_PiHarness_AgentVersionFromProbe` (mcp_seam_pi_test.go): end-to-end on the pi arm — file-scan row with no Version + the wiring-shaped source installed → `agent_version` renders the probe.
- `TestMCPSessionMetadata_PiHarness_AgentVersionMissingProbeStaysEmpty` (mcp_seam_pi_test.go): no probe installed → the field renders (shape unchanged) with an EMPTY value — never "unknown"/"n/a".
- `TestMCPSessionMetadata_AgentVersionPrecedenceRowWins` (mcp_tools_test.go): opencode rows keep theirs — an adversarially-installed probe LOSES to the live row's `1.18.15`.
- `TestPiSidecarWiringInstallsAgentVersionSource` (sessionstate_pi_wiring_test.go): the production wiring installs the source over the poller's store (a `harnessStatusSnapshot{AgentVersion: ...}` stored pre-wiring surfaces through `seamPiAgentVersion()`).

Mutation verification (each pin reddens under its mutation, then the tree restored):
1. Precedence inverted (`version = seamPiAgentVersion()` unconditionally) → RowWins FAILS.
2. Fallback removed (`version = ""`) → FromProbe FAILS.
3. Placeholder (`version = "unknown"`) → MissingProbeStaysEmpty FAILS.

---

## Key Decisions

- **Why the package-level accessor and not the seam client arm**: the busy truth enters the pi arm via `WithSeamStatusProvider` because its consumer is inside the client (`GetSessionStatuses`). The version's consumer is the RENDER (`mcpSessionMetadata`), so the value stops at the accessor — no new public option in `pkg/agent/pi`, no `SessionSummary.Version` semantic bend (the interface doc says arms leave unknown fields zero rather than guessing; filling a session-typed field with harness-level state at the arm would blur that line). Least new plumbing, same wiring point, precedence explicit where both values meet.
- **Zero-session pods stay `""`**: the fill is gated on rows existing — the field stays anchored to the listing, byte-identical to today's output shape for both harnesses when no sessions exist.
- **Test-state hygiene**: the accessor is package-level state shared across the test binary; every test that installs (or needs the absence of) a source resets it in `t.Cleanup` — no cross-test bleed.

---

## Evidence

- `go test ./cmd/workspace-agentd/...` green except the two pre-existing subprocess-shutdown failures (`TestSupervisePiSubprocess_GracefulShutdown` / `_RepeatSignalExitsAtOnce`) — verified to reproduce identically on the pristine tree (stash run) and documented as pre-existing on the parent commits; sandbox signal handling, unrelated to this change.
- gofmt / go vet clean.
- Gist: diff + test output (URL in the task's evidence field).
