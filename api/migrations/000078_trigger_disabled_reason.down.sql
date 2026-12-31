-- Reverse of 000078: drop the trigger disabled reason.
ALTER TABLE public.triggers
    DROP COLUMN IF EXISTS disabled_reason;
