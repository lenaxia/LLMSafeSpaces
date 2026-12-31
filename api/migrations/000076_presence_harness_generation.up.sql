-- 000076_presence_harness_generation — the harness generation on the
-- presence channel (tsk-olive-drifter-verifies): the chain reconcile's
-- same-generation liveness leg (pkg/board/resume_reconcile.go).
--
-- An agentd-spawned board worker is never admitted to the wsstate
-- ACTIVE set (admission rides the user proxy path only), and an IDLE
-- session's presence row publishes once at the transition and then
-- ages. So a worker idle without a declared wait had no live-process
-- evidence at all and was reaped as a refresh ghost. The publisher now
-- stamps the HARNESS GENERATION (one run of the supervised opencode/pi
-- child — NOT the agentd process: a child respawn inside one agentd
-- process is a new generation, and a sidecar-only restart that leaves
-- the child running is not):
--
--   * harness_generation: an opaque generation id, stamped on every
--     session row a publication lands and on the channel row.
--   * presence_channels.harness_generation_started_at: the generation's
--     start instant in the WRITER's clock domain (write time minus the
--     reported generation uptime — the one-clock rule published_at
--     follows), compared with the claim-mint clock.
--
-- Both are NULL for a publisher that predates the fields or has not yet
-- observed a generation: NULL is no evidence, never life.

BEGIN;

ALTER TABLE public.session_presence ADD COLUMN IF NOT EXISTS harness_generation text;
ALTER TABLE public.presence_channels ADD COLUMN IF NOT EXISTS harness_generation text;
ALTER TABLE public.presence_channels ADD COLUMN IF NOT EXISTS harness_generation_started_at timestamptz;

COMMIT;
