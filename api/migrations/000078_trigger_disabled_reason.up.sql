-- 000078_trigger_disabled_reason (tsk-junior-henna-wounds)
--
-- Why the platform disabled a trigger: 'destination_not_found' or
-- 'workspace_not_found' (a gate send's permanent destination failure),
-- 'consecutive_failures' (the auto-disable circuit breaker). NULL when
-- the trigger is enabled or was disabled by its owner. Re-enabling
-- clears it.

ALTER TABLE public.triggers
    ADD COLUMN IF NOT EXISTS disabled_reason text;
