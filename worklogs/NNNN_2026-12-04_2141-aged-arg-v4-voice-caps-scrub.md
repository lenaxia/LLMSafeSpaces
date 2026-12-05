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
  contexts, matched 1.8MB bodies, harness pace 55s)**:
  - W0 poison shape at scale (266 bullets, zero real calls):
    **8/10 fabricated** — pure-fake transcripts, truncated pure-fakes,
    and interleaved fake+real-call recaps (every prod flavor). The
    instrument reproduces the class when the starvation precondition
    holds.
  - W2 at scale: **20/20 clean** — #2141's B2 result holds at 5×
    scale (292KB/0/9 → 1.8MB/0/20).
  - v4 (user voice + caps + scrub) at W2 scale: **30/30 clean across
    two scrub designs** (20/20 marker-era, 10/10 final drop/empty),
    body 60% smaller, real calls still emitted.
  - **Marker rejection (design iteration, replay-validated)**: the
    first scrub replaced fabricated text with a textual marker — the
    W0+v4 arm then emitted THE MARKER VERBATIM (49-char turns) when
    no fresh real exemplars rode the wire: any assistant-voice text
    is an attractor. Final scrub drops pure-text fabricated turns
    entirely and empties call-bearing fabricated prefixes.
  - W0+v4 (final scrub, the decisive arm): **0/10 fabricated** —
    6/10 real tool calls, 4/10 brief task-prose turns ("One left —
    checking:"); the starvation-shaped stall survives at window 0
    (operator-explicit posture) but the FABRICATION class is dead
    even there. v4's rendering alone removes the class; window 2
    keeps the loop calling.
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
  `) are neutralized BEFORE the restructure — pure-text fabricated
  turns DROPPED from the wire list; call-bearing fabricated prefixes
  (the interleaved class) keep their structure with EMPTY content
  (the calls pair their role:tool results). Conservative: prose
  quoting the format does not match. Idempotent, content-keyed,
  byte-stable (original key order preserved). Marker-text scrubbing
  was replay-REJECTED — the W0+v4 arm emitted the marker verbatim
  when no fresh real exemplars rode the wire.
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
  overrides (0 is a legal cap — no `default` pipe), six garbage
  classes fail loudly (garbage voice, garbage cap string, fractional
  0.4, tiny exponent 1e-30, below-floor -2, non-bool scrub).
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

## Review round 0 (r0) — the rebase drift, caught

The reviewer's first round (CHANGES_REQUESTED) caught a real defect:
the rebase onto post-merge main replayed the marker-era v4 commit but
dropped the final-scrub commit, so the SHIPPED Go scrub was the
marker-replace variant the PR's own evidence rejected — while the
mirror, PR body, and worklog described drop/empty, and the marker-era
tests passed against the marker-era code (self-consistent, wrong).
The same review flagged: the garbage-class count claim (six vs the
committed five) and the unfilled decisive-arm placeholder in this
worklog.

Folded:
- Go `scrubFabricatedMessages` restored to the validated drop/empty
  semantics; `v4ScrubMarker` removed; tests pinned to drop/empty.
- **`TestAgedArgV4_MirrorScrubParity`** — the probe that would have
  caught the drift: Go vs the python mirror on fabricated-turn bodies
  under the FULL v4 default config (user voice, caps, scrub on),
  pinning message-sequence parity. It immediately caught one more
  real divergence (the mirror's trailing newline after
  `[/tool log]`) — fixed, mirror aligned to the Go oracle.
- The `1e-30` exponent-garbage case added to
  `TestAgedArgV4_GarbageFailsRender` (six committed classes now).
- The decisive-arm row filled above.

The r0 lesson, recorded for the next rebase: a conflict-free
cherry-pick of a SQUASHED-era intermediate can silently resurrect
superseded semantics — parity probes must cover the FULL config, not
just the v3 window shape.
