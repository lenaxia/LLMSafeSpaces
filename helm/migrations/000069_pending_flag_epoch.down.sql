-- 000069 down: drop the per-episode raise epoch (the event ids it
-- dimensions were audit rows — history keeps its written ids).

ALTER TABLE public.tasks DROP COLUMN IF EXISTS pending_flag_epoch;
