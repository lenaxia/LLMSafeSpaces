# Worklog: design 0075 — harness-neutral secret delivery (the #2252 extraction spec)

**Date:** 2026-12-08
**Related:** #2252 (the extraction epic), #2245 (r0–r4, PR #2246), #2226 (pi
arm, PR #2236), #1165 (opencode file arm), design 0057 (US-70.1/I3/I4/I7/I10/I12/I13),
design 0051 §D1, design 0075 (this doc's own file)
**Task:** tsk-chalky-frontier-squeals (delivery-core-extraction board, "Prelim:
the delivery-core design doc + contract inventory") — DESIGN ONLY, no
production code modified.

---

## What this lane did

The design gate for the delivery-core extraction: a full side-by-side
inventory of both supervisors' delivery wiring (opencode's `managedProcAdapter`
vs pi's `piSupervisor`), every semantic that must survive byte-identical
enumerated with its preserving pin, the `pkg/agentd/delivery` component API
(AtBoot / BeforeChildSpawn / OnResync + the env provider closure + state
snapshot accessors), the embedding contract (the ONE harness-specific line:
where the effective pairs land in the child exec + the per-harness
BoundaryDropKeys declaration), the migration order (design → extract →
opencode → pi → proof, stacked branches), and the pin → seam map the
implementation stories will be graded against.

The design doc is `design/0075_2026-12-08_harness-neutral-delivery.md`;
the same content is published as a gist (the implementation stories treat
the gist as their spec — see the board evidence).

## Divergences found (the plan did not anticipate; the doc rules them)

1. **Hook ordering** — opencode's `preSpawn` pulls env first, pi's
   `beforeSpawn` runs files first; both migration stories claimed "my
   harness's exact ordering". Ruling: the core runs files-then-env with an
   equivalence proof (disjoint state, disjunctive latches, both complete
   before the child build; only log-line order differs).
2. **Locking topology** — one `pullMu` (opencode) vs `envMu`+`filesMu` (pi);
   the core takes ONE mutex; no nesting exists anywhere so behavior is
   identical for every pinned interleaving.
3. **Boot shape** — pi has an explicit boot files pass (no env boot pass, the
   #2245 r1 docs-truth); opencode's boot pass IS its first preSpawn. Ruling:
   `AtBoot()` is the pi-shaped boot files pass; opencode simply doesn't call it.
4. **The password boundary drop** — opencode shadows
   OPENCODE_SERVER_PASSWORD structurally (parent env carries it), pi drops it
   explicitly at three layers (r4 adds the pre-rev delete). Ruling: the core
   generalizes the pi literal into per-harness `BoundaryDropKeys`.
5. **Rev recording site** — composeChild (opencode) vs the provider closure
   (pi): same semantic at different call depth; the provider owns it, the
   opencode one line routes through it.
6. **The credential_reload rev gate stays in the opencode adapter** (restart
   policy, not delivery state); the core only exposes
   `CredentialGatePeek()`.

## Evidence

- Branch `delivery-core/design` off `origin/main` `293d42110` (post-#2246
  merge; #2226-pi and #2245 both in).
- The doc cites file:line anchors for every inventory row and every semantic
  (verified against `293d42110`).
- Gist URL: https://paste.thekao.cloud/mike/9f6d924a779e419f862a3ad380441786
  (unlisted; created 2026-12-08T17:03:06Z; 42,398 bytes, byte-identical to
  the committed `design/0075_2026-12-08_harness-neutral-delivery.md`) —
  also recorded on the board task (the stories' spec pointer).
- No production code touched: `git diff --stat origin/main...HEAD` is
  docs-only (this doc, this worklog, COORDINATE.md).
