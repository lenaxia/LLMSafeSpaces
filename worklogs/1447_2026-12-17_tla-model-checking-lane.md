
## Adoption leg (2026-12-19, the orphaned-PR adoption lane)

The authoring session went offline with the PR APPROVED (3×) at head 1b570d27a
— authored against the two-model world. Adopted: merged origin/main —
COORDINATE.md (main's merged records + this lane's row appended),
CHANGELOG.md (main's top-[Unreleased] restructure taken; the TLC-lane entry
appended beneath it).

### THE MERGE RECONCILE — the #2396/#2398 model landings incorporated

While this lane was in flight, main landed (a) PR #2396 — the SprintBoard r2
reconcile (the reviewer-slot ruling: fleet members not slot members, the reap
idealization, the wrapper dedup) — which GREW the SprintBoard model's state
space (the r2 shape: 56,263 distinct vs the lane's pinned 30,103), and (b) PR
#2398 — the GenerationBreaker model, a THIRD MC_*.cfg the lane must bound. The
lane's own machine-enforced rules caught both (the drift gate and the
no-row gate fired exactly as designed — the born-red teeth work):

- `MC_GenerationBreaker` row added from a clean run at this tree: 8,244
  distinct / max 11,000 / prunes 1,588 / allowance 3,200 (the measured
  constraint coverage 29,590 fired : 31,178 evaluated). The README bounds
  table mirrored.
- `MC_SprintBoard` row re-pinned to the r2 model's CURRENT truth: 56,263
  distinct / max 74,000 / prunes 28,674 / allowance 58,000 (the measured
  coverage 172,806 : 201,480). The README bounds table mirrored. (The
  drift failure was the lane working: the run found 56,263 vs the
  documented 30,103 — the r2 model's state space outgrew the pre-r2 pin,
  and the 40,000 bound tripwired.)
- `MC_SessionPropagation` unchanged (1,002 distinct, PASS).

`bash spec/tla/run-tlc-lane.sh` at this tree: **LANE PASS — all 3 models
clean, state-space bounds verified** (SprintBoard 56,263 / SessionPropagation
1,002 / GenerationBreaker 8,244, every prune within allowance).
