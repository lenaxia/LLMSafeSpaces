-- 000062_session_presence (down) — drop the publisher's store and
-- restore the pre-v3 pending_origin vocabulary. The three new origins
-- (ask_loop, stuck_turn, stale_presence) have no down-rehome: any row
-- still carrying one clears the flag pair entirely (the paired-flag
-- constraint's exception is 'escalated'-on-failed only, which we do
-- not invent here) — an escalated row parked by v3 becomes a plain
-- in_progress row on rollback, which is the pre-v3 sweep's own honest
-- re-escalation path (the row re-enters the ladder and the owner is
-- re-asked through the old surfaces).

BEGIN;

ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
UPDATE public.tasks
    SET pending_input = false, pending_origin = NULL, wait_on = NULL, wait_reason = NULL
    WHERE pending_origin IN ('ask_loop', 'stuck_turn', 'stale_presence');
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'escalated'::text, 'dependency_abandoned'::text, 'drift_review'::text])));

DROP TABLE IF EXISTS public.presence_channels;
DROP TABLE IF EXISTS public.session_presence;

COMMIT;
