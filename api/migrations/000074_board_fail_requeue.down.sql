-- Reverse of 000074: drop the fail-verdict requeue columns. Requeued rows
-- fall back to plain creation-order FIFO; review rounds are forgotten.
BEGIN;
ALTER TABLE public.tasks DROP COLUMN IF EXISTS review_rounds;
ALTER TABLE public.tasks DROP COLUMN IF EXISTS requeued_at;
COMMIT;
