-- 000064_presence_watch_watermark — design 0073 lane 4b (issue #2151
-- Option 5, the delta leg; phase-1 state audit finding D6): the API
-- presence watcher's watermark poll index. The watcher is ONE poll per
-- API replica (not per workspace, not per viewer):
--
--     SELECT ... FROM session_presence sp
--     LEFT JOIN session_index si ON si.workspace_id = sp.workspace_id::text
--                              AND si.session_id = sp.session_id
--                              AND si.deleted_at IS NULL
--     WHERE sp.published_at > $watermark
--
-- published_at is the ONE clock domain the freshness read already
-- trusts (the store stamps it at write time — 000062), so the same
-- column serves as the watcher's change-detection watermark: a row the
-- publisher re-attests advances it, a row it stops re-publishing does
-- not, and the poll stays an index scan over the tail instead of a
-- table scan every 2s. The phrase join probes session_index's PRIMARY
-- KEY (workspace_id, session_id) — no additional index for it.
--
-- Read-only lane: no schema change to any table, no writer change —
-- the index is additive query support (and the down is a plain drop).

BEGIN;

CREATE INDEX IF NOT EXISTS idx_session_presence_published_at
    ON public.session_presence (published_at);

COMMIT;
