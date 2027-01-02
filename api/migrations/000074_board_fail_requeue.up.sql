-- 000074_board_fail_requeue (tsk-torrid-pulley-types, owner decision 2026-12-30)
--
-- A fail verdict no longer bounces a story in_review -> in_progress with a
-- slot-gate-exempt claim. It ends the reviewer's claim and re-queues the
-- story to BACKLOG, where it goes through the normal dispatch gates.
--
--   requeued_at    set by the fail-verdict requeue and by RC2's closed-
--                  unmerged drift re-entry; cleared by the next claim mint.
--                  candidateSQL orders requeued rows first, FIFO by this
--                  key, WITHIN the project (an ordering key, not a priority
--                  field: #1747 / design 0082 Q7 stand).
--   review_rounds  the per-story count of fail-verdict review rounds. At
--                  EngineConfig.ReviewRoundCap (default 5) the story lands
--                  failed (pending_origin='escalated') instead of re-queuing.
--                  rearm resets it.
--
-- Backfill: none. Existing rows read requeued_at NULL (never-started order)
-- and review_rounds 0.

BEGIN;

ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS requeued_at timestamptz;
ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS review_rounds integer NOT NULL DEFAULT 0;

COMMIT;
