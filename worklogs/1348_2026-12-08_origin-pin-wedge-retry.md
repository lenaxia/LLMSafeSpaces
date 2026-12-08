# Worklog: ci — the origin-plugin pin's third hang class: a bounded boot-wedge retry (harness hardening)

**Date:** 2026-12-08
**Related:** main CI red since Nov 20 21:36 (70 straight failures, the `Origin plugin freeze pin` lane), #2249 (the ceiling class — the other half of this lane's failures), the `port/opencode-2.4.5` effort (the eventual escape), the harness's two prior live-debugged hang classes (setsid 2026-09-13, stderr-to-file #1469 r2)

---

## The failure (the wedge class)

The pinned opencode 1.18.35 sometimes boots, serves `/global/health` green, then **wedges `POST /session`** — the create never completes and the server logs NOTHING past the config-load phase. Observed: run 48029396227 and every recent lane failure with the 128s test-internal deadline (`Post "http://127.0.0.1:PORT/session": context deadline exceeded`); reproduced locally in this workspace pod (the loopback client stuck in `transport.roundTrip` for the full window). The failure rate degraded over time: intermittent before ~Nov 20, ~always-failing since (70 straight on main; PR runs still pass intermittently — single boots still succeed).

The plugin under test is repo-owned and clean (pure `tool.execute.before` hook mutation, no I/O) — the wedge is inside the third-party binary. The eventual escape is the opencode 2.4.5 port (in flight); until it lands, the lane needs to survive the flake.

## The fix (the third workaround generation)

`wedgeRetryCreate` (integration_harness.go): on a failed session create against a healthy boot, kill the child (`srv.cancel`), wait for the port to free (`waitForPortFree`), boot a fresh child, retry the create once. A second failure returns a loud `deterministic breakage` error — **flake hardening, never error masking**: only the BOOT is retried, the test's assertions run in full against whichever server came up, and a real API error fails identically on both boots and surfaces verbatim.

`bootOriginHarness` routes its `SessionCreate` through the driver (each attempt mints its own 120s context; the reboot rebinds the same claimed port after the killed child releases it).

## Born-red pins (wedge_retry_test.go, fake-based — the full integration path is CI-validated; this sandbox's egress posture itself wedges boots)

- `TestWedgeRetryCreate_RebootsOnceAndRecovers` — a first-attempt deadline error triggers exactly one reboot; the recovery returns the session.
- `TestWedgeRetryCreate_SuccessDoesNotReboot` — the happy path never reboots.
- `TestWedgeRetryCreate_SecondFailureIsAnError` — a second failure returns the deterministic-breakage error carrying the retry's cause (never a silent pass).
- `TestWaitForPortFree` — the guard waits out a held port and passes a freed one promptly.

## Tests run

- `go test -tags=integration -run "TestWedgeRetryCreate|TestWaitForPortFree" ./pkg/agent/opencode/` — green.
- The full origin-plugin suite cannot validate in this workspace pod (the pod's own egress-restricted posture wedges the real binary's boots — the very class under test); CI's runner environment is the authoritative validator, and the retry should convert the ~50%-per-boot wedge into pass-unless-both-boots-wedge.

## Next steps

- #2249 (the ceiling bump) and this PR compose: whichever failure class a run hits, one of them covers it.
- The `port/opencode-2.4.5` effort retires the wedge root cause; this harness guard then becomes belt-and-braces history, like setsid and stderr-to-file before it.

## R1 (review round 1)

The reviewer's two findings: (1) the four pins carried the integration tag but NO CI step invoked them (the ci.yml filters ran only TestOriginPlugin / the permission-tier legs) — a future regression of the guard would ship green; the ci.yml freeze-leg filter now includes `TestWedgeRetryCreate|TestWaitForPortFree` (the fakes are closure-based, ~0.3s). (2) The PR body and this worklog cited two test names that did not match the tree — corrected to `TestWedgeRetryCreate_SuccessDoesNotReboot` and `TestWedgeRetryCreate_SecondFailureIsAnError`. The reviewer traced the reboot path itself (kill semantics, port guard, no double-Wait, worst-case timing, non-masking) — clean.
