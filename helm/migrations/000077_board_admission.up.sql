-- 000077: the board admission controller's columns (design 0082 §4.3, S2).
--
-- claim_admission is the seat class of a story claim: 'admitted' (a mint
-- through the count caps), 'continuation' (the coupling resume, M7 — the
-- only continuation, per the owner's 2026-12-30 simplification), 'reserve'
-- (S4a) and 'queued' (a denied re-admission: holds NO seat, keeps its
-- token and session). NULL reads as 'admitted' everywhere, so rows written
-- by older binaries count exactly as today's census counts them. No
-- backfill.
--
-- admission_queued_at is the queued state's FIFO key, set exactly when the
-- class is 'queued' (one representation).

ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS claim_admission text
  CHECK (claim_admission IN ('admitted','continuation','reserve','queued'));
ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS admission_queued_at timestamptz;
ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_admission_queued_ck;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_admission_queued_ck
  CHECK ((claim_admission = 'queued') = (admission_queued_at IS NOT NULL));
