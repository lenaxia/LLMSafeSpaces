-- Reverse of 000077: drop the workspace orchestrator pointer.
ALTER TABLE public.workspaces
    DROP COLUMN IF EXISTS orchestrator_changed_at,
    DROP COLUMN IF EXISTS orchestrator_note,
    DROP COLUMN IF EXISTS orchestrator_session_id;
