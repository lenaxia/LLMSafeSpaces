# Worklog: ci — the origin-plugin pin lane's 600s ceilings outgrew (the #2244 class, second lane)

**Date:** 2026-12-08
**Related:** the red `Origin plugin freeze pin` lane on main's post-#2246 CI (run 48029396227), #2244 (the race-lane ceiling bump this mirrors — commit 84bb7aca8)

---

## The failure (main is red on this lane, repeatedly)

Main's CI after the #2246 merge completed **failure** — only the `Origin plugin freeze pin` job:

```
panic: test timed out after 10m0s
	running tests:
		TestOriginE2E1816_PhraseTargetedSendMessage (35s)
```

The test was mid-flight at 35s when the step's `-timeout 600s` alarm fired — the suite's earlier E2E tests had already consumed the budget. The lane spins real pinned-opencode + real agentd subprocesses per test; CI runners are slower than local runs, and the suite has grown.

The same lane also failed on main's `ci/race` merge (run 47994402039) with the sibling symptom (POST /session `context deadline exceeded` at test-internal bounds — the same slow-runner pressure).

## The fix

The owner's #2244 pattern applied to the second lane: the four integration steps in the Origin plugin freeze pin job bump `-timeout 600s` → `1500s` (TestOriginPlugin, the permission-tier legs, TestOriginE2E, TestIntegration1722), with dated comments citing the failing run. The race lane already got this treatment (84bb7aca8: "cmd/workspace-agentd outgrew the 600s per-package race ceiling — died on the package timeout, not a real failure; locally the same package passes in ~75s").

Not touched: the coverage lane's `-race -short` 600s (green on current runs) and the race lane (already 1500s).

## Verification

- YAML structurally reviewed (comment-only + flag changes on four `run:` lines)
- CI on this PR is the verification: the Origin lane must pass under the raised ceiling

## Next steps

- If the lane still fails at 1500s, the next suspect is the 128s test-internal `POST /session` context deadlines under CI load — a separate, deeper investigation (server responsiveness under contention), not a ceiling.
