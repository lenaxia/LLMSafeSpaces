-- 000063_nudge_reaction_seq (down) — the ordinal anchor's store column.
-- No rows to rehome: the column is inert without the v3 consult (the
-- engine reads it only behind board.ladderV3, default off), and the
-- in-process marks it replaces are gone with lane 1's store (000062's
-- down already restores the pre-v3 vocabulary).

BEGIN;

ALTER TABLE public.tasks DROP COLUMN IF EXISTS nudge_reaction_seq;

COMMIT;
