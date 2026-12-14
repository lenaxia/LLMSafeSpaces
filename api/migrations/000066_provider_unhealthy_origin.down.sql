-- 000066_provider_unhealthy_origin (down) — restore the pre-breaker
-- origin vocabulary. Refuses only if live rows carry the origin (the
-- platform must be drained back through the pending_input exits first).

ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'escalated'::text, 'dependency_abandoned'::text,
        'drift_review'::text, 'ask_loop'::text, 'stuck_turn'::text, 'stale_presence'::text])));
