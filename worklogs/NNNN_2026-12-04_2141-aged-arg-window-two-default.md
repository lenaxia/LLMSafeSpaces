# Worklog: #2141 — the aged-arg recent-window default (0 → 2) and chart-owned BYO_AGED_ARG_RECENT_TOOL_CALLS

Task `tsk-solvent-balcony-indicates` (epic: Board reliability round 2 —
dead-claim grace loop, permission stalls, gate loss, and the v0.44.20
probe seams). The fabricated-transcript class of the #2133
emission-corruption family root-caused to the
v3 aged-arg restructure's zero default (#2141; #2133's escalation
seam — phantom board-writes with clean payloads — is a different,
still-open class): every tool call in
history rendered as a markdown bullet, so after a few turns glm-5.3's
context held ZERO real `tool_calls` emission examples and the model
pattern-continued the bullet format as its own text — fabricated
transcripts, finish=stop, loop exit, session stall. This lane landed
the validated fix.

## What shipped (PR #2142, branch fix/relay-2141-aged-arg-window)

- **Default 2** (`cmd/relay-router/agedarg.go`): the last 2 tool calls
  stay in verbatim tool-call form (pass-1 backward flatten; per-span
  protection). Every comment stating the zero default updated with the
  #2141 failure model; the 2026-11-18 emission-defenses audit carries a
  dated addendum superseding its "0 validated / >0 untested" claims
  (F3 inverted by the incident).
- **Chart ownership** (`helm/templates/llm-relay-router.yaml`,
  values `relayOnlyKeyDelivery.router.agedArgRecentToolCalls: 2`, new
  `llmsafespaces.agedArgWindowEnv` helper): the env-drift kill. The
  live deployment carried an out-of-band kubectl-set `0` (kill-switch
  era) that survived **158 helm revisions** because the chart never
  owned the name — env lists strategic-merge BY NAME, unowned live
  entries persist through every apply. Same-name chart ownership is
  what makes the next gitops apply overwrite the drift.
- **Born-red pins**: `TestAgedArg2141_EmissionStarvationArms` (A0
  starved / B2 last-2-verbatim with the poisoned fabricated-turn text
  faithfully in context, Go + python-mirror legs — the mirror in
  `scripts/1949-aged-arg-replay.py` now implements the window
  semantics and a `--recent-window` CLI), config pins (default 2,
  explicitly), chart-render pins, and the red-team fold's drift
  detector: the `llm_relay_byo_aged_arg_recent_window` gauge (boot
  wiring pinned in `TestBuildBYOServerPinsAgedArgCompactor` — 7 on
  the env-override construction, 2 on the default) and the
  `LlmRelayAgedArgWindowPoisoned` alert (existence pinned in
  `TestMonitoring_PrometheusRule_ContainsAllAlerts`, shape pinned in
  `TestAgedArgRecentToolCalls_DriftAlertRenders`).
- **Reconciliation**: the v0.44.21+ rollout resets the drifted
  deployment env to chart truth; post-deploy verification reads the
  relay log line `(recent window 2)` + the fleet census, filed to
  #2141.

## The r2 review round (folded — salvage session)

- **agedarg2141-parity-probe-indentation (test-integrity,
  merge-gating)**: the fold commit's 9-body parity probe
  (`TestAgedArg2141_AnomalyWindowParity`) shipped an invalid python
  heredoc — `res[name] = {}` at 8 spaces under a `for w` loop dedented
  to 4 (`IndentationError`), so the package failed wherever python3
  existed and silently skipped elsewhere; the parity pin asserted
  nothing anywhere. Fixed to the 4-space shape of the arms test's
  probe; re-run WITH python3 on PATH (the test is its own regression
  lock) — green.
- **drift-detector-pins-absent (test-integrity, merge-gating)**: the
  drift detector shipped with zero coverage and two false CHANGELOG
  pin claims. Folded: `TestBuildBYOServerPinsAgedArgCompactor` now
  gathers the gauge from the built server (7 on the override
  construction, 2 on the default — the `setAgedArgRecentWindow`
  wiring cannot vanish silently), and the alert is pinned twice
  (existence via `TestMonitoring_PrometheusRule_ContainsAllAlerts`,
  expr/severity via `TestAgedArgRecentToolCalls_DriftAlertRenders`);
  the CHANGELOG's pin claims now name the actual tests.
- **pr-body-2133-scope-and-numbers (docs-truth, advisory)**: scope
  tightened to "the fabricated-transcript class of #2133" (the
  escalation seam — phantom board-writes with clean payloads — is a
  different, still-open class; #2133 must not be closed on this
  merge); the census corrected to the author-measured 4 sessions /
  13 parts (ws 6a15f9c5: 1/1; ws 7eaa3f1b: 3/12 — the PR body's 2/7
  was an undercount); the megastorm line now reads "0 immediately
  post-rollout, then #2030's residual tail" (~4-5× rate reduction,
  not elimination — the residuals are why #2030/#2055 exist).

## The r0 review round (folded)

- **agedarg-window-env-silent-zero (robustness)**: the first helper
  draft regex-gated numeric shape and floored at -1, but fractional
  inputs ("0.4", "1e-30", "-0.5", "3.5") passed both gates and
  int64-truncated silently to env "0"/"3" — the reviewer validated
  with live helm renders on the first head. Folded: post-coercion
  integrality fail (non-integral input fails the render loudly) +
  the four truncation cases locked into
  `TestAgedArgRecentToolCalls_GarbageFailsRender`.
- **worklog-sentinel-missing (style)**: this file.

## Incident notes worth keeping

- **The class bit this lane's own session, live, while building the
  fix**: at ~03:10Z a `git add && git commit && git log` tool call
  returned a plausible FABRICATED success result (commit hash
  `4813f1d0e` + the exact commit message) for a commit that never
  existed (no object, no reflog, tree still dirty). The workspace
  rides the relay at window 0 (relay log lines 03:03Z, both replicas);
  the session was mid-task with a long restructured history — the
  exact dose/staleness profile.   Re-ran with verified exit codes and
  `rev-parse`; real commit landed. Filed to #2141 as live evidence.
  Census same morning (corrected, author-measured): 4 sessions / 13
  fabricated parts (ws 6a15f9c5: 1/1; ws 7eaa3f1b: 3/12) — the first
  3h-UTC count of 2/7 was an undercount.
- **Local chart-test verification needs helm on PATH** (the chart
  helper skips otherwise): installed to `~/.local/bin/helm` in the
  workspace pod; the skip is silent in local runs and the first
  chart-pin run silently passed nothing until the binary was present.

## Verification on the final head

- `go test ./cmd/relay-router/ -count=1` (python3 on PATH) — full
  package green, including the executed Go↔python parity leg, the
  #2141 arm pins, the now-valid 9-body `TestAgedArg2141_AnomalyWindowParity`
  probe, and the gauge-extended `TestBuildBYOServerPinsAgedArgCompactor`.
- `go test ./helm/ -count=1` (helm on PATH) — full chart suite green
  including the drift-alert render pin and the ContainsAllAlerts
  entry.
- `make fmt-check` — clean; `python3 -m py_compile
  scripts/1949-aged-arg-replay.py` — clean.
- CI on PR #2142: all substantive checks pass (full race suite,
  -short, kind-cluster posture gate, review job); the only reds are
  the documented systemics (Trivy #2140 npm CVEs in the frontend
  lockfile; the origin-plugin freeze pin) — byte-identical on main,
  not diff-related. The r2 reds on `Test (-short)` and `Test (full
  suite, race)` were the IndentationError above — fixed on this head.

## Handoff

Post-rollout (v0.44.21+): verify the relay restructure log line shows
`recent window 2`, the deployment env matches chart truth, and the
fleet census shows zero new fabricated-bullet parts in the window;
append the note to #2141 (the live canary leg of the charter's
proof-of-fix requirement).
