-- 000065_board_subscriptions — design 0076 §4 (board-entity
-- subscriptions: story/epic/project watch edges + idempotent wake
-- delivery): the subscription REGISTRY. One row per (entity,
-- subscriber) edge of the bipartite session→entity wake graph — the
-- board's own store class (the board_events/tasks family), surfaced by
-- the REST/MCP subscription tools and consulted by the matcher at
-- app.go's publisher chain.
--
--   * entity_kind uses the REST wire terms ('task' | 'epic' |
--     'project') — the board's established wire term for story is
--     task; the MCP layer accepts 'story' and maps it.
--   * entity_id is the CANONICAL uuid (short ids resolve at
--     admission); subscriber is the canonical raw harness session id
--     (phrases never stored — the addressing surface resolves them,
--     the #1816 discipline).
--   * events is the per-kind closed vocabulary filter (§5), EMPTY =
--     all events for the kind; anything else is refused at admission.
--   * UNIQUE (entity_id, subscriber) is the idempotence key: a
--     re-subscribe updates the events set and returns the same row
--     (upsert), mirroring 0071's session-watch registry.
--
-- The matcher's consult is ONE indexed read over entity_id (no edges =
-- no enqueue — the no-subscriber cost is one indexed miss); the
-- terminal-transition DELETE and the dead-subscriber sweep both key on
-- the same two indexes. Pending wakes live in Redis (boardsubwake:{ws},
-- the #2152 asknotify pattern) — never here.

BEGIN;

CREATE TABLE IF NOT EXISTS public.board_subscriptions (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id    UUID NOT NULL,              -- the entity's project (scope + sweep)
    entity_kind   TEXT NOT NULL,              -- 'task' | 'epic' | 'project' (REST wire terms)
    entity_id     UUID NOT NULL,              -- canonical UUID (short ids resolve at admission)
    subscriber    TEXT NOT NULL,              -- canonical harness session id (raw; phrases render at read)
    events        TEXT[] NOT NULL,            -- per-kind closed vocabulary (§5), default = all
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (entity_id, subscriber)
);
CREATE INDEX IF NOT EXISTS board_subscriptions_entity_idx
    ON public.board_subscriptions (entity_id);
CREATE INDEX IF NOT EXISTS board_subscriptions_subscriber_idx
    ON public.board_subscriptions (subscriber);

COMMIT;
