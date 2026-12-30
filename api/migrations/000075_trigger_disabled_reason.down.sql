-- Reverse of 000075: drop the trigger disabled reason.
ALTER TABLE public.triggers
    DROP COLUMN IF EXISTS disabled_reason;
