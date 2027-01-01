-- Reverse of 000079: drop the trigger disabled reason.
ALTER TABLE public.triggers
    DROP COLUMN IF EXISTS disabled_reason;
