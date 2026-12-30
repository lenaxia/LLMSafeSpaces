-- Reverse of 000073: drop the durable session tombstones. Rows deleted
-- while the table existed stay deleted; only the resurrection guard goes.
DROP TABLE IF EXISTS public.session_tombstones;
