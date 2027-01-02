-- Reverse of 000079: drop the admission controller's columns. Older
-- binaries never read them.
ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_admission_queued_ck;
ALTER TABLE public.tasks DROP COLUMN IF EXISTS admission_queued_at;
ALTER TABLE public.tasks DROP COLUMN IF EXISTS claim_admission;
