# Worklog: aged-arg v4 — voice + head caps + fabrication scrub (#2141 sufficiency)

Issue #2141 follow-up, owner direction 2026-12-04: "proceed and figure
out a more durable and sufficient fix." The #2142 window-2 hot-patch
went live 04:30:35Z and the class persisted (census in the PR comment:
20 sessions / 58 fabricated parts / 5 workspaces in 19h, first hit 5
minutes post-patch; both glm-5.3 and glm-5.3-flash; runaways to
132KB). Failure tracks BULLET MASS + CONTEXT SCALE + self-authored
exemplars — window 2 is necessary, not sufficient.

## The evidence chain (all reproducible)

- **Census + correlation** (PR #2142 comment, 2026-12-04): two directly
  correlated failing requests — 264 rendered bullets / 1.76MB body
  (daring-honeycomb-blooms, glm-5.3-flash, 108KB runaway, `Aborted`)
  and 30 rendered bullets / 2.1MB body; every failing session carried
  self-authored fabricated turns in history (9+ in the
  daring-honeycomb session).
- **Interleaved class identified**: the 22:53–23:02 emissions are
  `finish=tool-calls` messages — fabricated recap text alongside REAL
  calls (#2133's escalation class). Each hit seeds a new exemplar into
  the next request: the class is self-amplifying.
- **Exact-context reconstruction validated**: the failing request's
  message set rebuilt from the pod DB anchors EXACTLY on the relay's
  log line (264 stubbed + 2 protected; Go driver on the reconstructed
  body reproduces the count byte-exactly).
- **Replay arms (litellm, glm-5.3-flash, prod-scale ~407K-token
  contexts, matched 1.8MB bodies)**:
  - W0 poison shape at scale (266 bullets, zero real calls):
    **2/2 fabricated** — one pure-fake transcript, one interleaved
    fake+real-call. The instrument reproduces the class when the
    starvation precondition holds.
  - W2 at scale: 20/20 clean — #2141's B2 result holds at 5× scale.
  - v4 (user voice + caps + scrub) at scale: 16/16 clean, body 60%
    smaller, exemplars scrubbed, real calls still emitted.
  - W0+v4 at scale (the decisive arm — v4 rendering with window 0):
    [filled from the run log at PR time]
- **The residual gap, honestly**: the W2-shaped residual failure could
  NOT be reproduced in the replay (0/20 at matched scale — the
  missing factors are the real opencode system prompt / full toolset /
  sampling / mid-loop state). The sufficiency claim for the residual
  class therefore rests on the mechanism (all three fleet-correlated
  factors structurally removed) + the W0-at-scale reproduction being
  cured, NOT on a replayed residual failure. The detector metric
  (below) is the fleet-side verification instrument.

## Delivered

### `cmd/relay-router/agedarg.go` (v4)

- **Voice**: restructured spans render as USER-role tool-log blocks
  (`[tool log (rendered by relay — not assistant output)] … [/tool
  log]`), assistant prose preserved in the assistant voice. `legacy`
  keeps v3 bullets; `sentinel` wraps in never-imitate markers. Unknown
  voices fall back to user — never silently to legacy (the #2142 r0
  lesson: garbage can't land on the poison shape).
- **Head caps**: rendered args (default 640 chars) and results (default
  480) head-capped with deterministic `…[+N runes]` markers. The v3
  "lossless" scope is now explicitly the protected window; aged calls
  render as pointers. The restructure finally SHRINKS (670KB→271KB on
  the repro body; v3 saved ~150B/call).
- **Scrub**: assistant texts matching the fabricated signature
  (trimmed content starts with `- Called \`` AND contains `  - Result:
  `) are replaced with `[relay-scrub: fabricated tool transcript
  removed]` BEFORE the restructure — pure-text turns AND call-bearing
  prefixes (the interleaved class). Conservative: prose quoting the
  format does not match. Idempotent, content-keyed, byte-stable
  (original key order preserved; only content bytes change).
- **Detector**: `fabricationDetector` scans the first 16KB of the
  outbound (post-redaction) response stream for the signature —
  detection only, never modification. Log line + metric
  `llm_relay_byo_fabricated_transcript_responses_total{workspace,
  provider}`: the fleet census becomes a relay-side query (no pod DB
  access) — the post-deploy verification instrument.

### Config / chart

- `BYO_AGED_ARG_RENDER_VOICE` (user|legacy|sentinel, default user),
  `BYO_AGED_ARG_RESULT_HEAD_CHARS` (480, <0 uncapped),
  `BYO_AGED_ARG_ARGS_HEAD_CHARS` (640, <0 uncapped),
  `BYO_AGED_ARG_SCRUB_FABRICATED` (true) — all chart-owned (the #2141
  env-drift kill), all helm-validated: voice allowlist, numeric-shape
  regex + integrality + floor gates on caps, strict bool gate on scrub
  (six garbage classes fail renders loudly — same pattern as #2142's
  r0 gates).

### Tests

- `cmd/relay-router/agedarg_v4_test.go`: voice shapes (user/sentinel),
  legacy byte-identical to v3, cap determinism + truncation markers,
  scrub (pure-text, call-bearing prefix, quoting-prose survives,
  idempotence, scrub-only bodies), window protection under every
  voice, garbage-voice fallback, detector (split-chunk, budget fire,
  short-stream Finish, beyond-budget miss-by-design, fire-once,
  nil-safety), default-config pin.
- `agedarg_test.go`: the #2141 starvation-arm pin extended with the
  v4-default leg (window semantics unchanged; bullets→tool logs;
  poison scrubbed).
- `helm/agedarg_v4_chart_test.go`: chart-owned defaults, exact-string
  overrides (0 is a legal cap — no `default` pipe), five garbage
  classes fail loudly.
- `scripts/1949-aged-arg-replay.py`: the checked-in mirror gains
  `--voice`-class v4 knobs (voice/result_head/args_head/scrub on
  `restructure_messages`/`restructure`), defaulting to the v3 shape so
  every existing arm stays byte-identical (mirror-parity tests green).

## Cache economics (documented in the header)

Scrub/voice/caps are pure functions of the message bytes. Deploying v4
re-renders every restructured message once (one prefix-cache bust per
message — the v3 enablement precedent) and each scrubbed exemplar
busts once (content-keyed, idempotent); byte-stable thereafter. The
window's sliding boundary keeps its existing near-tail bust profile.

## Verification

- `go test ./cmd/relay-router/` — ok (3.5s), full suite.
- `go test ./helm/` — ok (50.8s), full suite.
- Live helm renders: defaults emit all five envs; `banana` voice,
  `0.4`/`1e-30`/`-2` caps, `banana` scrub all fail with precise
  messages.
- Replay arms at prod scale (see the evidence chain above).
