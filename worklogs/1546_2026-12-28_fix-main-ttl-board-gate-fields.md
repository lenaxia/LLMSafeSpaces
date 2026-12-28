# Fix main: ttl_board_gate.go referenced removed BoardPendingWork fields

Date: 2026-12-28

## Problem
`main` at 74703567d did not compile the controller. `controller/internal/workspace/ttl_board_gate.go:55`
(added by #2580, settings audit S2) logged `counts.InReview` and `counts.Failed`, while #2594
(settings audit S3) narrowed `BoardPendingWork` to `{Total, Backlog, InProgress, ReviewClaims,
PendingInput, Projects}`. Both merged green on their own, but not together. Lint (`txacquire-lint`) and the
posture gate failed on every PR rebased onto main.

## Fix
- The TTL deferral message now logs `ReviewClaims` ("N review claim(s)"), the same as the idle-suspend
  veto message in `idle_suspend_veto.go`.
- `ttl_board_gate_test.go` expects "5 pending row(s)", because #2594 also changed the shared
  `incidentCounts()` fixture from 6 rows to 5.

## Verification
- `go build ./controller` OK; `go vet ./controller/internal/workspace/` OK.
- `go test -run 'TTL|BoardPending|IdleSuspend' ./controller/internal/workspace/` OK.
