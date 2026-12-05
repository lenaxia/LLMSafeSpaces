# Worklog: Fix pi ConfigWriter marker path — every Apply died on the read-only container root (pi session-create 500s, round 2)

**Date:** 2026-12-05
**Session:** Diagnosed and fixed the second failure behind the pi workspace session-create 500s (after #2150's HarnessRouter panic fix)
**Status:** Complete

---

## Objective

With v0.44.23 deployed (the #2150 fix live), `POST .../sessions/new` on the pi workspace still returned 500 — now as `internal_error: session_create_failed (pi command get_state failed: unknown error)`. Diagnose and fix per repo rules (TDD, adversarial review).

---

## Work Completed

### Diagnosis

- API logs: the pi adapter now runs (panic gone), the pod-side pi child spawns, but pi answers `get_state` with `success:false` and an EMPTY error string (`transport.go`'s `unknown error` placeholder).
- Pod inspection (`f6857bbd...-214faf5c`, single-container mode: main `workspace` container runs agentd/supervise-pi as PID 1; `agentd` native sidecar init runs `--sidecar`):
  - `/pi-agent` (the pi agent dir, `LLMSAFESPACES_PI_AGENT_DIR`) contains NO `models.json`/`settings.json` — only pi's own empty `{}` state files. pi runs with zero provider/model config.
  - Sidecar log: `boot pi-config normalize failed ... pi config writer Apply: render: remove /model-resolution-warning.json: read-only file system`.
  - API logs (both the old pod at 05:16 and post-rollout at 07:31): `agentpush: agent resync failed ... apply_failed` — every secrets-batch apply failed the same way, so provider credentials never landed.

### Root cause

`ConfigWriter.warnPath()` defaulted the unresolvable-model marker to the **parent of the agent dir** (`filepath.Dir(w.dir)`), documented against the assumed layout `/sandbox-runtime/pi`. The controller mounts the pi agent dir at a volume root — `/pi-agent` — whose parent is `/`, and the container root is read-only (`ReadOnlyRootFilesystem`): `os.Remove` on a RO mount returns EROFS even for nonexistent paths, so `renderLocked`'s final marker step failed and **every** `Apply` (boot normalize, secrets resync, relay injection) returned an error. The four config files render BEFORE the marker, but the callers treat Apply's error as a failed materialization — the pod never gained a provider config, and pi fails commands with a bare `success:false`.

The opencode side already colocates its marker INSIDE the agent-config's directory (`secrets.go: modelResolutionWarningPath`, `us4b_paths.go: modelWarnPathFromEnv`) — the pi beside-dir default was the outlier, and the pi tests had to override it to keep markers isolated (the awkwardness was visible in `newTestWriter`'s comment).

### Fix

1. `pkg/agent/pi/configwriter.go`: the marker now defaults INSIDE the agent dir (`<dir>/model-resolution-warning.json`) — as writable as the config files themselves, safe wherever the dir is mounted (including volume roots with read-only parents). `WithModelResolutionWarningPath` remains for explicit relocation. Doc comments (package parity paragraph, constant, option) updated to the new default.
2. `cmd/workspace-agentd` reader alignment (the us4b discipline "writer and reader must derive the same way"): new `piModelWarnPathFromEnv()` derives the healthz marker coordinate from `LLMSAFESPACES_PI_AGENT_DIR`; `healthzRoute` uses it on the pi leg (`harnessIsPi`). Previously pi pods read the opencode agent-config coordinate — the pi marker was unread by construction.
3. Tests switched from the inside-dir override to the default (they now pin the production coordinate).

### Regression pins (TDD — red first, then green)

- `TestApply_SurvivesUnwritableAgentDirParent` (pkg/agent/pi): writable agent dir inside a chmod-0555 parent carrying a stale marker — `Apply` must succeed. Red pre-fix (remove → EACCES → Apply error); green post-fix.
- `TestConfigWriter_MarkerDefaultsInsideAgentDir` (pkg/agent/pi): unresolvable model → marker at `<dir>/model-resolution-warning.json`, nothing beside the dir. Red pre-fix; green post-fix.
- `TestHealthzRoute_PiMarkerCoordinate` (cmd/workspace-agentd): real route-level wiring — pi env reads the pi-dir marker; opencode env keeps the agent-config coordinate and does not leak the pi marker. Red pre-fix; green post-fix.

---

## Key Decisions

- Fix at the pi package default (inside-dir) rather than a wiring override at one construction site: the EROFS class is generic to ANY volume-rooted agent dir, and the beside-dir default had zero live readers (the only agentd reader derives from the opencode config path). The opencode precedent (marker inside the config's directory) is now the shared convention.
- `ensureBootPiConfig` needs no override after the default change — the single production construction site (sidecar_mode.go:224) feeds boot normalize AND all runtime applies via the `AgentConfigWriter` seam, so one default fixes all paths.

## Assumptions (stated and validated)

1. The get_state failure and the missing config are the same failure. **Validated:** `/pi-agent` empty + sidecar EROFS warn + API `apply_failed` resync failures; the pi children spawn and answer (session-create reaches pi).
2. Every Apply fails at the marker step, not just boot. **Validated:** same error class at boot (05:40:47 pod boot) and resync (API `apply_failed` at 05:16/07:31 on two pod generations).
3. The pi marker had no beside-path readers. **Validated:** grep — agentd readers use `modelWarnPathFromEnv` (opencode-derived) or the (now pi-aware) healthz route; the pi statusz leg never read it.
4. The full `cmd/workspace-agentd` suite hangs locally. **Validated pre-existing:** clean main also times out at 420s (two different tests hung per run; machine-local resource contention — CI's full-suite + race jobs run green on main). Targeted suites for every touched area pass.

## Known separate findings (not addressed here — filed for follow-up)

- `materialize: password read failed, MCP entry stamped disabled: open /sandbox-cfg/password: permission denied` (pi pod sidecar only; an opencode pod shows no such warn): the sidecar cannot read the sandbox-cfg password, so the platform MCP entry is stamped disabled on pi workspaces. Needs its own uid/mount-topology investigation.
- The pi statusz leg (`buildPiStatuszHandler`) surfaces no model-resolution warnings (pre-existing gap, both harnesses' statusz parity).

---

## Blockers

None. Deploy note: after rollout the pod needs one secrets resync to land the provider config (the API retries pushes; the resync handler also self-heals a pulled-but-unapplied batch). Existing pi workspaces' pods roll with the new agentd delivery digest.

---

## Tests Run

- `go test ./pkg/agent/pi/ -timeout 120s` — ok (full package).
- `go test ./cmd/workspace-agentd/ -run 'TestHealthz|TestModelResolution|TestStatusz' -timeout 180s` — ok.
- `go test ./cmd/workspace-agentd/ -run TestApplyBatch_AnchorSurvivesStalledStageCredentials` — ok (18.9s; full-suite local hangs are pre-existing on main, see assumption 4).
- `go build ./...`, `golangci-lint run pkg/agent/pi/... cmd/workspace-agentd/...` — clean (after moving an unrelated untracked WIP file, `sessionstate/busy_age_test.go`, out of the tree; it is NOT part of this change and was restored).

---

## Next Steps

- PR → AI review → merge → release 0.44.24 → ops-prod bump → verify: models.json lands in `/pi-agent`, the resync `applied` response, and `POST .../sessions/new` on the pi workspace returns 2xx.
