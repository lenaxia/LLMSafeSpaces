-- 000066_provider_unhealthy_origin — the empty-turn circuit breaker's
-- escalation origin (2026-12-13 provider-exhaustion incident).
--
-- The breaker (agentd-side detection, platform-side parking): N
-- consecutive zero-part assistant turns on a claim-holder session park
-- the claim as pending_input origin provider_unhealthy — the typed
-- condition ("provider/generation unhealthy: <last provider error>")
-- rides wait_reason, the claim is KEPT (pending_input suspends the
-- claim lifecycle — depose and the re-claim ladder both refuse, so
-- attempts stop burning), and board_health's waiting section renders
-- the row with its cause. The exits are the pending_input transitions
-- (the manager's resume / requeue), exactly like the other owner
-- questions (stuck_turn, stale_presence, ask_loop).
--
-- The 000052 paired-flag constraint already admits any origin this
-- check admits; existing rows are untouched.

ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'escalated'::text, 'dependency_abandoned'::text,
        'drift_review'::text, 'ask_loop'::text, 'stuck_turn'::text, 'stale_presence'::text,
        'provider_unhealthy'::text])));
