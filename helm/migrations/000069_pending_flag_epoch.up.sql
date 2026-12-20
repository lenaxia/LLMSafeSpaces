-- 000069: the pending_input flag's per-episode raise epoch
-- (tsk-smooth-myriad-remembers, review r0 finding 1).
--
-- The retraction (the setter's in-place undo) made flag→retract→re-flag
-- a same-attempts worker cycle: the deterministic engine event id
-- engine:flag:<task>:<attempts> replayed the first raise's id,
-- recordEventTx's ON CONFLICT DO NOTHING swallowed the second question,
-- and the subscribed question wake silently never minted. The epoch
-- (incremented at EVERY raise, never reset) is the per-episode
-- uniqueness dimension: the flag/flagretract event ids gain :<epoch>
-- and never repeat within an episode — no raise's question is lost.

ALTER TABLE public.tasks ADD COLUMN IF NOT EXISTS pending_flag_epoch integer NOT NULL DEFAULT 0;
