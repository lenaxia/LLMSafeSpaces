-- Reverse of 000078: drop the round-robin cursor. Older binaries never
-- read it.
DROP TABLE IF EXISTS public.board_admission_last;
