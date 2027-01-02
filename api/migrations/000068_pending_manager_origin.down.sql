-- Down 000068: re-home any 'manager'-origin rows to 'worker' (the
-- pre-fix vocabulary's only worker-class park origin), then restore the
-- pre-000068 CHECK. The 000062 down's re-home precedent: the added
-- origin has no down identity of its own — a down-migrated row keeps a
-- valid origin, not a stranded one.

UPDATE public.tasks SET pending_origin='worker' WHERE pending_origin='manager';

ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'escalated'::text, 'dependency_abandoned'::text,
        'drift_review'::text, 'ask_loop'::text, 'stuck_turn'::text, 'stale_presence'::text,
        'provider_unhealthy'::text])));
