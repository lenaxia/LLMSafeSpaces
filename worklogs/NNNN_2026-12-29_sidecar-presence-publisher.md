# Worklog: sidecar mode never started the board presence publisher (P0)

**Date:** 2026-12-29
**Session:** orchestrator (rational-abbey-wiggles), workspace 091fa3f6
**Status:** Complete (PR open)

## Objective
Restore board presence for opencode workspaces in agentd sidecar mode before the API's presence watchdog escalates every in-flight claim (ChannelDownEscalation = 2h after the last beat).

## Work Completed
- Root cause (found by the cluster-side orchestrator after the 0.44.80 re-flip): `startBoardPresencePublisher` was called from `main.go:348` (single-container) and `sidecar_pi.go:322` (pi sidecar) only. `sidecar_mode.go` `runSidecarCommand` armed reseed and the watchdog for the opencode sidecar's authority, but never the publisher. The last presence POST for 091fa3f6 came from the pre-flip pod.
- Extracted `armSidecarAuthorityLoops` with an injectable starter set. It arms reseed → watchdog → publisher, skipping the publisher on pi (already started by `piPresencePublisherStart`).

## Key Decisions
- Skip the publisher for pi in this helper, to avoid a second loop.
- Kept the kind-lane assertion (presence reaches the API from an opencode sidecar pod) as a follow-up so the fix can ship before the escalation deadline.

## Blockers
None.

## Tests Run
- `go test ./cmd/workspace-agentd/ -run 'ArmSidecarAuthorityLoops|SidecarAuthorityLoopStarters|TestSidecar|BoardPresence'`: ok.
- Red demo: with the publisher call disabled, `TestArmSidecarAuthorityLoops_OpencodeStartsPresencePublisher` fails; restored, it passes.
- `go build`, `go vet ./cmd/workspace-agentd/`.

## Next Steps
Release as a patch (0.44.81), roll 091fa3f6. Follow-up: a K15 kind assertion that an opencode sidecar pod's presence reaches the API.

## Files Modified
- `cmd/workspace-agentd/sidecar_mode.go`
- `cmd/workspace-agentd/sidecar_presence_publisher_test.go`
- `CHANGELOG.md`
- `worklogs/NNNN_2026-12-29_sidecar-presence-publisher.md`
