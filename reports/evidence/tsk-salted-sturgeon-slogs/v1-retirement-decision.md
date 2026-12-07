# v1 emission machinery retirement — the RE-DECISION (tsk-salted-sturgeon-slogs)

The first soak's record (`../tsk-pristine-mosaic-puzzles/v1-retirement-decision.md`)
stood at **NO-GO / HOLD** with three re-decide conditions. This file re-decides
on the re-soak's evidence (`soak-review.md`, window 2026-12-07T04:22:01Z →
05:19:52Z, v0.44.28/v0.44.29 boundary, the ACTIVATED fleet).

## The re-decide conditions, as they landed

1. **F1 fixed (the wedge arm respects pending_input/user-waits) and pinned —
   MET.** PR #2204 (merged, deployed with v0.44.28): the root-cause guard
   (the coupling's resume half resumes only its own parks), the verdict-site
   belt (the wedge write re-checks `NOT pending_input`), the nudge arm and
   the failed-nudge reclaim belt, and the reserved wait-reason prefix — with
   pins 2203-A–F (A/B/D demonstrated red on the pre-fix tree; C the no-regression control; E/F added in r1) and the full
   pkg/board integration suite green.

2. **A re-soak with an ACTIVATION plan, the presence channels going fresh —
   MET in substance, degraded in measurement.** The activation method was
   the owner's GO on option (a′): Rolling-via-GitOps (ops PR #2952) — the
   strictly-safer substitute for the recorded forceRoll directive (drain-
   aware #761, zero in-flight cuts, the zero-cut guarantee demonstrated on
   the soak worker's own workspace). 3 of 4 active workspaces rolled (two at
   04:12–04:13, one IN-WINDOW at ~04:25 — its worker's turn-end); the
   publishers are live on the rolled fleet. The counter evidence of the
   channels' freshness engaging the consult was eaten by the mid-window api
   restart (the uncoordinated v690/v691 chart churn at 05:02:54Z — 17
   minutes BEFORE the .29 bump merge that closed the window).

3. **The re-soak passes: M1 ≥ 90% on live presence, ZERO false-wedges, M3
   recorded with dispositions — NOT MET on the instrument record.** M2's
   substance is VERIFIED: the first soak's only confirmed false-wedge class
   (the declared-user-wait wedge) is closed and LIVE-PROVEN — this story's
   own row sat in a declared user-wait for 1h38m+ across the pre-window
   sweeps, the full window, a mid-window api restart, and the boundary, and
   is INTACT at every fresh read (the first soak's failure landed at 45
   minutes); every recoverable counter segment shows zero wedges. But the
   pre-registered PASS bar demanded the three metrics non-vacuous, and M1/M3
   are vacuous on counters (the restart ate the active segment; the
   post-restart fleet's only claimed rows were this story's frozen wait and
   one busy worker) — with M2's counter line carrying the r2 undercount
   caveat. **This is not a FAILED gate (no false wedge observed); it is a
   DEGRADED instrument window.**

## The recommendation: **NO-GO on deletion now — HOLD one final cycle, on the now-activated fleet.**

The reasoning, against the first soak's own standard ("remove the fallback
before the replacement is proven"):

- The expensive part is DONE and PERSISTENT: the fleet is activated (the
  channels publishing; the consult engaging under the F8 coverage gate),
  the .29 counters re-baseline on the successor pods, and the .29 agentd
  (the pi stuck-busy + first-turn ordering fixes) rolls on drain-aware under
  the recorded second roll event. The next release cycle's window inherits
  all of it — the first window where M1/M3 can be non-vacuous on live
  presence with the fix in the fleet, at the cost of one ordinary cycle.
- The blocker that forced the first HOLD is closed and live-proven (M2's
  substance above) — this HOLD is not a doubt about the fix; it is the
  pre-registered instrument bar refusing a quiet pass on a vacuous-measured
  window (exactly the discipline the first soak's NO-GO invoked in reverse).
- The v1 machinery remains not-implicated and not-load-bearing-for-the-fix;
  one more cycle of belt costs nothing against deleting the fallback before
  the v3 presence surface has carried ONE clean instrumented window.

Nothing deletes before this gate records a GO (the first soak's standing
rule, unchanged).

## The owner's decision

- [ ] **GO — delete the v1 machinery** (file artifacts + the ungated-emission
  rollback path) — recorded against the re-soak's substance (M2's class
  live-proven, the activation real, the instrument degradation documented
  as restart-circumstantial, not behavioral).
- [ ] **NO-GO (the soak worker's recommendation) — HOLD one final cycle** on
  the activated fleet; the next window's M1/M3 settles the instrument bar.
- [ ] **STAY as permanent belt** — the v1 half never deletes.

Owner: ________________ Date: ________

(Recorded by the re-soak worker, wayward-zinc-pearls, 2026-12-07. The
recommendation stands until the owner ratifies otherwise; no v1 machinery is
deleted before this gate records a GO.)
