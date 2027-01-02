# Worklog: Test binaries never reach the live platform

**Date:** 2026-12-28
**Session:** tsk-fabled-deckhand-remembers
**Status:** Complete (PR open; awaiting review)

---

## Objective

Running `cmd/workspace-agentd` tests inside a workspace pod created 10 real
board projects named `p1`. `TestMCPEnvelope_BoardDeclaredSessionIDNotice`
calls `board_create_project` assuming the automation deps are unset. In a
pod, `LLMSAFESPACE_API_URL`, `WORKSPACE_ID` and `/var/run/bootstrap/token`
are all live, so the call went to the real board.

---

## Work Completed

### Central env isolation and endpoint guard

- `cmd/workspace-agentd/platform_env_isolation_test.go`:
  `isolatePlatformEnvForTests`, called from `TestMain`. It unsets
  `LLMSAFESPACE_API_URL`, `LLMSAFESPACE_API_PUBLIC_URL` and `WORKSPACE_ID`,
  and points `LLMSAFESPACE_BOOTSTRAP_TOKEN_FILE` and
  `LLMSAFESPACE_BOOTSTRAP_SECRETS_OUT` at a path that does not exist.
  Re-exec'd helper children skip it, because they inherit the env.
- `pkg/testguard`: `CheckEndpoint` refuses a non-loopback URL when
  `testing.Testing()` is true, unless
  `LLMSAFESPACES_TEST_ALLOW_LIVE_ENDPOINTS=1`. The error shows only the
  scheme and host.
- Guard call sites: `platformAPIURLFromEnv` (the one env resolver behind
  `automationDeps`, `harnessPodEnv` and `mcpRenameWorkspace`),
  `opencode.Client.automationCall`, `fetchBootstrapSecrets` and
  `fireWorkspaceRefresh`.
- Pins in `platform_env_isolation_pin_test.go`. Each uses a fail-on-hit
  `httptest` server as the "live" platform:
  - with pod env plus isolation, the leaking path sends zero requests;
  - control: without isolation, the same path does reach the server;
  - with a non-loopback listener on the host's interface IP, every guarded
    path is refused and sends zero requests; the opt-in lifts the guard.
- `TestMCPRenameWorkspace_MissingTokenFile` now uses `http://127.0.0.1:1`
  instead of `api.example.com`.
- `docs/contributing/testing.md`: new section, "Tests run inside workspace
  pods".

### Review round 0 follow-up

- `pkg/agent/opencode/loopback_automation_test.go`:
  `TestSeam_AutomationCallRefusesNonLoopbackInTests` pins the
  `automationCall` transport guard directly. A seam client built with
  `https://platform.example.com` and a counting transport gets a
  `testguard` error from `TriggerList` and the transport sees zero
  requests. With the opt-in set, the same call reaches the transport.
  A loopback `httptest` control still completes the call.
- This worklog restructured into the mandated sections.

---

## Key Decisions

- One central guard (`TestMain` isolation) instead of per-test fixes:
  every test in the package inherits it, including tests added later.
- A second, independent defense (`pkg/testguard`) at each call site that
  builds a platform URL, so a test that sets live env by mistake fails
  loudly instead of mutating state. Loopback is always allowed because
  `httptest` binds 127.0.0.1.
- Opt-in is an explicit env var (`LLMSAFESPACES_TEST_ALLOW_LIVE_ENDPOINTS=1`)
  rather than a build tag, so a deliberate live test stays one line.
- Error text redacts the URL to scheme and host, so tokens in userinfo or
  query never reach test logs.

---

## Blockers

None.

---

## Tests Run

- Mutation: disabling the isolation makes
  `TestPlatformEnvIsolation_PodEnvNeverReachesPlatform` fail with
  `request escaped ... POST /internal/v1/automation/board/projects`.
  Disabling the resolver guard makes the GuardRefusesNonLoopback subtests
  fail, including a real escaped `POST /internal/v1/workspace-rename`.
- Ran the targeted agentd subset in the pod before and after the change.
  Before: 49 failures, several caused by live platform reads. After: 22.
  One was `TestMCPRenameWorkspace_MissingTokenFile`, now fixed. One was
  `TestPiBridgeDedupe_GenerationBumpResetsTheLedger`, which passed 3 of 3
  runs in isolation. The other 20 also fail on main in a pod (phrase
  rendering) and are not caused by platform env.
- `go test ./pkg/agent/opencode/ -run TestSeam_ -count=1`: pass.
  Mutation: replacing the `automationCall` guard with a no-op makes
  `TestSeam_AutomationCallRefusesNonLoopbackInTests/non-loopback_refused_with_zero_requests`
  fail ("An error is expected but got nil"); restored, it passes.

---

## Next Steps

- After merge, nothing further for this story. If another package grows a
  platform client, call `testguard.CheckEndpoint` on its base URL and add
  the env vars it reads to `isolatePlatformEnvForTests`.

---

## Files Modified

- CHANGELOG.md
- cmd/workspace-agentd/bootstrap.go
- cmd/workspace-agentd/e2e_test.go
- cmd/workspace-agentd/mcp_harness_tools.go
- cmd/workspace-agentd/mcp_tools.go
- cmd/workspace-agentd/mcp_tools_test.go
- cmd/workspace-agentd/platform_api_env.go
- cmd/workspace-agentd/platform_env_isolation_pin_test.go
- cmd/workspace-agentd/platform_env_isolation_test.go
- cmd/workspace-agentd/refresh_workspace.go
- cmd/workspace-agentd/resync_secrets_test.go
- docs/contributing/testing.md
- pkg/agent/opencode/loopback.go
- pkg/agent/opencode/loopback_automation_test.go
- pkg/testguard/testguard.go
- pkg/testguard/testguard_test.go
- worklogs/NNNN_2026-12-28_test-isolation-platform-env.md
