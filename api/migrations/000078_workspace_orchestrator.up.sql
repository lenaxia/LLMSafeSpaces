-- 000078_workspace_orchestrator (tsk-junior-henna-wounds)
--
-- Every workspace has exactly one orchestrator session. The pointer lives
-- on the WORKSPACE row, so "at most one" is structural (a column holds one
-- value); every move is a compare-and-set on this column.
--
--   NULL       unset: a workspace created before this release, until the
--              backfill pass designates or provisions one;
--   'pending'  being provisioned (the default for every new workspace, a
--              backfill with no eligible session, or a heal after a
--              definitive harness loss);
--   otherwise  the harness session id of THE orchestrator.
--
-- orchestrator_note records how the pointer last moved (designated,
-- provisioned, healed, moved, replaced) for the one-time UI note;
-- orchestrator_changed_at is when.
--
-- Adding the column without a default leaves every existing row NULL
-- (backfill); the default then applies to new rows only.

BEGIN;

ALTER TABLE public.workspaces
    ADD COLUMN IF NOT EXISTS orchestrator_session_id text,
    ADD COLUMN IF NOT EXISTS orchestrator_note text,
    ADD COLUMN IF NOT EXISTS orchestrator_changed_at timestamp with time zone;

ALTER TABLE public.workspaces
    ALTER COLUMN orchestrator_session_id SET DEFAULT 'pending';

COMMIT;
