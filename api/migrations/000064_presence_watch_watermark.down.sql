-- 000064_presence_watch_watermark (down) — the watcher's poll index.
-- Additive query support only: no rows, no columns, no writers. The
-- watcher degrades to a seq scan without it (correct, slower) — never
-- a correctness dependency.

BEGIN;

DROP INDEX IF EXISTS public.idx_session_presence_published_at;

COMMIT;
