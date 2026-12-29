-- 000074_session_index_orphaned (session anti-entropy S5)
--
-- Kept-for-operator rows: history-bearing session_index rows that the
-- harness no longer has. The reconcile pass never auto-deletes a row
-- with history (DefaultReapGuard), so before S5 these rows were counted
-- toward the top-level quota forever, with nothing to show or purge them.
--
-- orphan_confirmations counts the passes on which the by-ID probe gave
-- a DEFINITIVE not-found verdict for the row (a list miss alone never
-- counts). orphaned_at is stamped when the count reaches the pass's
-- confirmation threshold: from then on the row is listed by
-- GET /workspaces/:id/sessions/orphaned, can be purged, and is excluded
-- from CountTopLevelSessions. Both reset when the session is seen live
-- again (listed by the harness, or alive by ID).
--
-- Down is a plain column drop: the marks are reconcile bookkeeping and
-- the next pass re-derives them.

BEGIN;

ALTER TABLE session_index
    ADD COLUMN IF NOT EXISTS orphan_confirmations integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS orphaned_at timestamp with time zone;

COMMIT;
