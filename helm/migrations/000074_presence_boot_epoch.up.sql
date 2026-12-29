-- 000074_presence_boot_epoch — the agentd boot epoch on the presence
-- channel (tsk-olive-drifter-verifies): the chain reconcile's
-- same-boot liveness leg (pkg/board/resume_reconcile.go).
--
-- An agentd-spawned board worker is never admitted to the wsstate
-- ACTIVE set (admission rides the user proxy path only), and an IDLE
-- session's presence row publishes once at the transition and then
-- ages. So a worker idle without a declared wait had no live-process
-- evidence at all and was reaped as a refresh ghost. The publisher now
-- stamps its process identity on every publication:
--
--   * agentd_boot_id: an opaque per-process id (stable for one agentd
--     process, new on every restart). Stamped on every session row the
--     process publishes and on the channel row.
--   * presence_channels.agentd_booted_at: the process boot instant in
--     the WRITER's clock domain (write time minus the reported uptime —
--     the same one-clock rule published_at follows), so the board can
--     compare it with the claim-mint clock without pod clock skew.
--
-- Both are NULL for a publisher that predates the field (an old agentd
-- image): NULL is no evidence, never life — the pre-fix behavior.

BEGIN;

ALTER TABLE public.session_presence ADD COLUMN IF NOT EXISTS agentd_boot_id text;
ALTER TABLE public.presence_channels ADD COLUMN IF NOT EXISTS agentd_boot_id text;
ALTER TABLE public.presence_channels ADD COLUMN IF NOT EXISTS agentd_booted_at timestamptz;

COMMIT;
