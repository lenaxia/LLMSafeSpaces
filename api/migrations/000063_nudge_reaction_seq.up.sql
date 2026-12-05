-- 000063_nudge_reaction_seq — design 0073 §3.4 (lease ladder v3, lane 2):
-- the ordinal wedge question goes store-native. The nudge stamp pass
-- (post-#2129 stampLadderNudgeTx) gains one read: the assignee's
-- session_presence.reaction_seq at stamp time, written to
-- tasks.nudge_reaction_seq. The wedge predicate becomes
-- presence.reaction_seq > tasks.nudge_reaction_seq — two store reads,
-- one writer class (the agentd fold, anchored on the durable harness
-- event log), replica-safe and restart-safe (the in-process nudge marks
-- and their NudgeMarkKnown re-nudge loop die with this column's
-- authority; probe A row 7).
--
--   * NULL (the default) = NO anchor: the sentinel was stamped without a
--     presence row (the session never published — the no-evidence-rung
--     degradation, §3.6) or under the pre-v3 graph. The v3 reaction arm
--     never evaluates an unanchored sentinel — "never wedge on an
--     unmeasured silence" — and the row falls to the heartbeat floor.
--   * The column's lifecycle is owned by the STAMP alone: it is written
--     only in the nudge stamp transaction (the #2129 stamp-first
--     ordering unchanged — the anchor read rides the same short
--     transaction, strictly before delivery), and read only while the
--     nudge slot is live. Clearing the slot clears the anchor's
--     reachability; a stale value on a slot-less row is inert (every
--     mint/exit resets nudge_id, and the stamp overwrites on re-arm).
--   * The advance-clock re-key (#2043, 0073 §1 R2) is deliberately NOT
--     a column: the keyed writer set (stage transitions, verdict
--     writes, claim mints) already writes stage_entered_at
--     in-statement on every site, so the v3 predicates key on
--     stage_entered_at (+ the assignee-attributed store-advance belt
--     the due-mark already derives) — no new clock column to drift.

BEGIN;

ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS nudge_reaction_seq bigint;

COMMIT;
