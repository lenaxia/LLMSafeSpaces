# Design review R1 — lease ladder v3 (sensor consolidation)

## 1. Reviewer attestation

- **Reviewer:** AI design reviewer (fresh context, this session), chartered by the story's "AI
  reviewer until APPROVED" process clause. Not the designer, not the red-team session; no shared
  context beyond the repo.
- **Head reviewed:** `04fb06185` on `design/lease-ladder-v3-sensor-consolidation` (branch tip, PR
  #2138, 3 commits, 4 files, 875 insertions — **docs-only confirmed** via
  `git diff origin/main...HEAD --stat`: 0073, 0074, the raw red-team findings, the worklog; no
  product code).
- **Read in full:** `design/0073_2026-12-03_lease-ladder-v3.md` (511 lines),
  `design/0074_2026-12-03_lease-ladder-v3-red-team.md` (116 lines). **Skimmed:**
  `reports/evidence/tsk-leisure-vocalist-folds/red-team-findings-v1.md` (the reviewer's raw
  findings, provenance), `worklogs/NNNN_2026-12-03_lease-ladder-v3-design.md` (the NNNN placeholder
  matches repo convention — a `chore(repolint)` bot assigns numbers post-merge, cf. `6928ee76b`).
- **Also verified:** the board story charter (`tsk-leisure-vocalist-folds`, full description and
  acceptance criteria); `make fmt-check` → **exit 0**; PR #2138 open, non-draft; code anchors
  spot-checked against the working tree — `applyRenewTx` / `stampLadderNudgeTx` /
  `pendingCoupling` (`pkg/board/reconciler.go:1837/1979/1323`), `boardBusyRenewCap = 3`
  (`reconciler.go:274`), `boardTransportV2Enabled` (`cmd/workspace-agentd/board_transport_v2.go:40`),
  `reconcileSessionState` (the authority-consult precedent, `api/internal/handlers/`), and
  `board_record_progress` confirmed absent from the shipped surface (F7's claim is true —
  `board_turn_ledger.go:62` says so itself).
- **Not consulted:** nothing was edited in `design/0073` or `0074`; this file is the review's only
  write.

## 2. Per-criterion verdict table

| # | Criterion (verbatim) | Verdict | One line why |
|---|---|---|---|
| 1 | Design doc complete: G1–G4 specified; every current arm ruled DELETE/DEMOTE/KEEP with its justifying failure-mode; sensor failure-mode table (direction + bound) complete | **MET** | G1 (two-tier authority, R1–R4 + bounded Tier B), G2 (advisory demotion table), G3 (`session_presence` schema + five named knobs with defaults), G4 (rulings table) are all specified; all eight charter arms (marked ◆) plus nine surrounding arms are ruled with failure-mode and v3 location; the §5 table covers every lease-moving sensor class with direction + bound — two tabulation gaps noted as MINORs below (the missing rows' analysis exists in the doc body). |
| 2 | Stress matrix: all 16 incident rows have a specified, bounded behavior; detection-latency budget met or exceptions argued | **MET** | Every row terminates in a number, a named knob, or a named escalation; the two argued exceptions (mid-turn coverage floor, publisher-down) are stated with honest arithmetic (2h/45m = 2.67 ≈ "2.7 lease windows" as claimed); row 2's two terminals (zero-tool ≤ 1 window + 1 sweep; tool-answering ≈ 40m → `stuck_turn`) are internally consistent with rows 1/16 (cap × ~10m + 1 window). |
| 3 | Red-team report delivered: false-dead, false-alive, livelock, unbounded-latency, single-sensor-corruption attacks each answered; separate adversarial reviewer pass recorded | **MET** | 0074 records the separate fresh-context reviewer (`velvet-brochure-mows`), the verbatim first-draft FAIL (9 findings: 2 BLOCKER / 6 MAJOR / 1 MINOR), the disposition table, and the reviewer's closing CONFIRMATION VERDICT: PASS verbatim; all five attack classes map to concrete findings and answers; four disposition mappings spot-checked against the amended 0073 (F1, F2, F5, F9) — all accurate; the four confirmation new-attack notes are folded (row-2 terminal, escalation-backlog pin, soak metric; the harness-class filter lands in §11 lane 2 — see finding 2). |
| 4 | Evolve-vs-rebuild ruling argued with explicit criteria | **MET** | §10 argues five explicit criteria (migration cost, blast radius, pin survival, publisher complexity, red-team verdict) per side, rules EVOLVE, and carries an explicit reversal trigger to the implementation stories — not vibes. |
| 5 | (Implementation-story plan + issue cross-links — separate later criteria, **not this review's gate**) | **N/A — verified only** | Cross-link confirmed on #2132 only; #1847 and #1906 show **no** design cross-link as of this review (their comment feeds end in October). Recorded as finding 3 so the later criterion is not judged on a false premise. |

## 3. Findings

No BLOCKERs. Three MINORs for the record:

1. **MINOR — §5's sensor table is incomplete at its own granularity (criterion 1's table, not its
   substance).** The table's rows are per-state/per-sensor and cover R1, R2, R3, `mid_turn`,
   `suspended_ask`, the channel heartbeat, `deleted_at`, and the advisory bundle — but omits
   `presence.state='idle'` (the §3.5 due-mark input), `presence.state='dead'` (the reclaim
   corroboration), and `last_frame_at` (the `FrameSilenceBound` input), despite the §5 preamble
   claiming "every sensor in the v3 plane". The failure modes for all three ARE argued with bounds
   elsewhere in the doc (§8.4 stale-idle → "worst case one nudge a live worker answers"; §8.6
   wrong-idle/wrong-dead → harness-lie + deliberate-write classes; §3.3/§8.4 frame-silence-alone
   never settles + the authority consult), and none of the three can renew or defer a lease — so
   the load-bearing claim (no single sensor's corruption flips safety) survives. **Minimal fix:**
   add three rows (or one footnote pointing at §3.3/§8.4/§8.6) so the table matches its own
   preamble — a docs-only edit on the PR.
2. **MINOR — §3.2's `session_presence` schema omits the harness-class discriminator the rest of
   the design depends on.** §3.4 rules pi rows "non-authority class (`harness='pi'`)" and §11
   lane 2 specifies a "harness-class filtered" due-mark leg, but the schema declares no `harness`
   (or authority-class) column; likewise the class filter for the §3.5 due-mark predicate lives
   only in §11 lane 2, not in §3.5's own prose (0074 §4 note 2 asked for the filter to apply to
   every presence consult). An implementer can resolve both trivially, but the schema table is
   what lane stories get filed against. **Minimal fix:** add the column to the §3.2 listing and
   one qualifying clause in §3.5 — docs-only.
3. **MINOR (note for the record; not this review's gate) — the issue cross-links exist on 1 of 3
   issues.** The review briefing stated the cross-links on #1847/#1906/#2132 were "already
   posted"; verification (full comment streams via `gh`) finds the cross-link only on #2132
   (posted 2026-12-03, accurate and substantive). #1847 (11 comments, last 2026-10-23) and #1906
   (4 comments, last 2026-10-28) carry none. This is a later acceptance criterion and does not
   gate this review; it is recorded so the lane posts the two missing links before that criterion
   is evaluated, rather than it being assumed done.

**Process constraints (binding on the lane) — all honored:** the diff is docs-only (4 files, 875
insertions, zero product code); `make fmt-check` exits 0; PR #2138 was opened early and carries
the full lane (3 commits); the worklog's NNNN placeholder matches the repo's bot-numbering
convention. One non-lane observation: an untracked stray `frontend/tests/e2e/_land-probe3.spec.ts`
sits in the working tree — it is NOT in the branch diff or the PR, so it is not a lane violation,
but it should not ride along accidentally in any future commit.

## 4. Closing

The design is complete against the charter's asks, internally consistent under every check
performed (arm inventory vs the code's actual arm set, matrix bounds vs the row-16 arithmetic,
disposition table vs the amended text, knobs and lanes vs the named code anchors), implementable
as specified, and honestly red-teamed — the three findings above are record-keeping-grade gaps,
none load-bearing.

**DESIGN REVIEW VERDICT: APPROVED** — all four gated criteria are MET; the three MINORs (two
one-line doc amendments, two missing issue cross-links) are recorded for the lane and the later
criteria, not blocking.

---

## Postscript — disposition verification (2026-12-03, same reviewer session)

The designer reported all three MINORs landed at `82dafefae` and requested no further round. The
claims were verified before being recorded (a disposition is a claim until checked):

1. **§5 rows — VERIFIED.** The table now carries `presence.state='idle'` (due-mark trigger; the
   wrong-idle truncation bounded at one gratuitous challenge; the boot rule and harness-class
   guards in the corruption column), `presence.state='dead'` merged with `deleted_at`
   (two-source agreement for the fast path, `presence_inconsistent` on disagreement), and
   `presence.last_frame_at` (the `FrameSilenceBound` input; frame-silence-alone-never-settles
   restated in the row). Each has direction + bound — finding 1 closed.
2. **§3.2 `harness` column + §3.5 filter — VERIFIED.** The schema declares
   `harness text NOT NULL` (the authority class, 'opencode' vs 'pi'), and §3.5 now reads
   "…applies to EVERY presence consult — this leg included" (grep-confirmed at line 227) —
   finding 2 closed, including its lost-edit root cause (the designer's parallel-edit-race
   account is consistent with what I saw at `04fb06185`: the row-2/lane-2/lane-4 edits of the
   same batch were present while §3.5's was not).
3. **Cross-links — VERIFIED LIVE.** REST-API confirmation of the designer's comments on
   #1847 (2026-12-03T22:37:43Z) and #1906 (2026-12-03T22:37:51Z), each referencing 0073/#2138;
   #2132's was already live at review time — finding 3 closed for the later criterion's
   evaluation.

The disposition diff (`04fb06185..82dafefae`) is docs-only (0073 + the worklog, 30 insertions);
`make fmt-check` is unaffected (markdown-only changes; the Go tree is untouched). Two cosmetic
nits observed in the amended §5, neither re-opened: `deleted_at` now appears in two rows (the
merged dead-evidence row plus the original standalone row — redundant but consistent), and one
"§2047" for "#2047" typo.

**The verdict is unchanged by this postscript: DESIGN REVIEW VERDICT: APPROVED** — recorded at
`04fb06185`, now with all three MINORs verified closed at `82dafefae`. No further review round
required.
