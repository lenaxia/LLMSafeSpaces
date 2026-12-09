-- 000065_board_subscriptions (down) — drop the subscription registry.
-- The pending wakes live in Redis (boardsubwake:{ws}); this drop loses
-- only the edges, which the surfaces can re-subscribe.

BEGIN;

DROP TABLE IF EXISTS public.board_subscriptions;

COMMIT;
