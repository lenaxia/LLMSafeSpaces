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

## Work Completed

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

## Verification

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
