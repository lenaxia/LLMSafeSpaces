# Worklog: #2141 — the aged-arg recent-window default (0 → 2) and chart-owned BYO_AGED_ARG_RECENT_TOOL_CALLS

Task `tsk-solvent-balcony-indicates` (epic: Board reliability round 2 —
dead-claim grace loop, permission stalls, gate loss, and the v0.44.20
probe seams). The #2133 emission-corruption family root-caused to the
v3 aged-arg restructure's zero default (#2141): every tool call in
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
  explicitly), chart-render pins.
- **Reconciliation**: the v0.44.21+ rollout resets the drifted
  deployment env to chart truth; post-deploy verification reads the
  relay log line `(recent window 2)` + the fleet census, filed to
  #2141.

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
  exact dose/staleness profile. Re-ran with verified exit codes and
  `rev-parse`; real commit landed. Filed to #2141 as live evidence.
  Census same morning: 2 sessions / 7 fabricated parts in the first 3h
  UTC.
- **Local chart-test verification needs helm on PATH** (the chart
  helper skips otherwise): installed to `~/.local/bin/helm` in the
  workspace pod; the skip is silent in local runs and the first
  chart-pin run silently passed nothing until the binary was present.

## Verification on the final head

- `go test ./cmd/relay-router/ -count=1` — full package green
  (34 AgedArg-family tests incl. the executed Go↔python parity leg and
  the new #2141 arm pins).
- `go test ./helm/ -count=1` (helm on PATH) — full chart suite green
  including the new pins.
- `make fmt-check` — clean; `python3 -m py_compile
  scripts/1949-aged-arg-replay.py` — clean.
- CI on PR #2142: all substantive checks pass (full race suite,
  -short, kind-cluster posture gate, review job); the only reds are
  the documented systemics (Trivy #2140 npm CVEs in the frontend
  lockfile; the origin-plugin freeze pin) — byte-identical on main,
  not diff-related.

## Handoff

Post-rollout (v0.44.21+): verify the relay restructure log line shows
`recent window 2`, the deployment env matches chart truth, and the
fleet census shows zero new fabricated-bullet parts in the window;
append the note to #2141 (the live canary leg of the charter's
proof-of-fix requirement).
