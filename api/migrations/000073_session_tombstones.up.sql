-- 000073_session_tombstones (session anti-entropy S4, tsk-upland-spangle-reviews)
--
-- A DURABLE per-session tombstone that outlives the session_index row.
-- Before this, the only death marks were the row's own deleted_at (which
-- the delete-effects tail hard-deleted together with the row) and the
-- wsstate tombstone (a 30-minute Redis TTL). Any row-creating writer that
-- arrived later (a late RecordMessage, Register from /seen or /title, the
-- board gap sweep, the busy snapshot, usagestream) re-minted the row, and
-- with history it became a permanent kept_for_operator ghost counted in
-- the top-level quota (root-cause report N1, TLA+ NEG_DeleteWithoutTombstone).
--
-- Contract:
--   * the delete-effects tail inserts the tombstones for the deleted tree
--     and removes its rows in ONE transaction; the delete reports done
--     only after that commit;
--   * every row-creating session_index writer (EnsureSessionRegistered and
--     each execWithMintedPhrase leg) inserts only WHERE NOT EXISTS a
--     tombstone, in the same statement;
--   * the quota count and the sidebar listing exclude tombstoned rows, and
--     the reconcile pass hard-cleans any tombstoned row that lingers.
--
-- Keyed like session_index (text workspace id, no FK: workspaces are
-- soft-deleted and session_index is deliberately un-FK'd). Harness ids are
-- never reused, so a tombstone never shadows a live session. short_id
-- records the phrase the row held at death (informational; phrases are not
-- unique across dead rows, so nothing resolves through it).
--
-- Backfill: every death-marked row that still lingers becomes a tombstone.

BEGIN;

CREATE TABLE IF NOT EXISTS public.session_tombstones (
    workspace_id text NOT NULL,
    session_id text NOT NULL,
    short_id text,
    deleted_at timestamp with time zone DEFAULT now() NOT NULL,
    PRIMARY KEY (workspace_id, session_id)
);

INSERT INTO public.session_tombstones (workspace_id, session_id, short_id, deleted_at)
SELECT workspace_id, session_id, short_id, deleted_at
FROM public.session_index
WHERE deleted_at IS NOT NULL
ON CONFLICT (workspace_id, session_id) DO NOTHING;

COMMIT;
