# Worklog: real-binary IRSA credential-delivery leg

**Date:** 2026-12-27
**Session:** Board task `tsk-ember-condor-greets` (coverage audit S3, gap 2; `test-audit/01-matrix.md` §3 row 8, §4 "IRSA empty credential", `raw/incidents.md` §5).
**Status:** Complete (pending CI and revert-run evidence linked from the PR)

## Problem

The IRSA incident (0.44.77) took three fixes (#2534, #2540, #2569), all unit-only. The behaviour that turned an empty key into an outage is inside the opencode binary: 2.x resolves a stored `{"type":"key"}` credential before its SigV4 path. No test drove the real binary through boot → runtime reload → restart → generation flip, and `IsIRSABacked` appeared in no integration test.

## Change

- `cmd/workspace-agentd/credential_delivery_irsa_v2_integration_test.go`, `TestV2CredentialDelivery_IRSAReloadNoEmptyKey`. The setup is the production IRSA render plus `baseURL` pointed at a fake Bedrock. The fake accepts only SigV4-signed `converse-stream` calls and answers with a hand-encoded AWS event stream. The AWS default chain gets static env credentials as the IRSA stand-in. The leg runs four phases in order:
  1. **Precondition.** A stored empty key makes the turn fail with 0 signed calls; once it is deleted, the turn authenticates. This proves the binary's precedence, so the later phases are not vacuous.
  2. **#2534.** `applySecretsBatch` runs an IRSA llm-provider plus env-secret batch through the production `newCredentialStager`. No empty key may be stored. The restart is requested, the binary reboots onto the same data dir, and a turn authenticates.
  3. **#2540.** A pre-fix row is seeded and the binary restarts. The row survives the restart (precondition). `startBootCredentialSweep` must remove it, and a turn authenticates.
  4. **#2569.** A pre-fix row is seeded, the binary restarts, and a proxy answers `/api/info` as 1.x HTML. The real `resolveServerGeneration` with the production `credentialSweepOnGenerationFlip` latches V1, and the boot sweep gives up NotV2 (precondition: the row is still there). The proxy is then flipped. The latch must flip, the row must go, and a turn authenticates.
- Production seams, all behaviour-neutral:
  - `newCredentialStager` and the boot sweeper use `getAgentAddr()`, which is `localhost:4096` in production.
  - `bootCredentialSweepBound` and `bootCredentialSweepRetry` are now vars.
  - The `credentialSweepOnGenerationFlip` hook is extracted, and `main.go` and `sidecar_mode.go` both use it.
- Harness: `StartIntegrationServerWith{DataDir}` and `Stop()` for restarts onto the same data dir.
- `ci.yml` `origin-plugin-pin`: a new 2.x-gated step that fails unless the leg prints `--- PASS:`.

## Evidence

- Local run on the pinned 2.5.1 binary: PASS in 12s.
- Local semantic reverts, each applied alone:
  - #2534 (drop the PushCredentials IRSA/empty-key skip) → the #2534 phase fails: "the runtime reload stored an empty-key credential".
  - #2540 (`startBootCredentialSweep` runs no sweep) → the #2540 phase fails.
  - #2569 (`resolveServerGeneration` ignores onFlip) → the #2569 phase fails.
- CI red runs for the three reverts are on throwaway PRs, linked from the PR.
