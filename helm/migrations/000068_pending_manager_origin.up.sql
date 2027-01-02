-- 000068: the pending_input flag-op's ORIGIN stamps the SETTER CLASS
-- (tsk-smooth-myriad-remembers, the 2026-12-16 live diagnosis).
--
-- Until now every move_stage flag-set stamped pending_origin='worker'
-- regardless of the surface — a human UI drag and a manager-grade agent
-- set were indistinguishable from the worker's own question. The
-- usability fix needs the setter class on the row: a WORKER-set flag
-- retains its in-place retraction (the setter's live claim token is the
-- resume path), while a MANAGER-set park keeps its manager-only exits —
-- the worker must not withdraw a park it did not make.
--
-- The value 'manager' joins the origin vocabulary; the 000052 paired
-- constraint (pending_input=true ⇒ pending_origin NOT NULL) already
-- admits it. Existing rows are untouched: every pre-migration flag-set
-- was stamped 'worker' and worker-set flags keep that origin's
-- semantics.

ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'manager'::text, 'escalated'::text, 'dependency_abandoned'::text,
        'drift_review'::text, 'ask_loop'::text, 'stuck_turn'::text, 'stale_presence'::text,
        'provider_unhealthy'::text])));
