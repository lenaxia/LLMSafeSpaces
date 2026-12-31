-- Reverse of 000075: drop the session-revocation epoch. Revocation falls
-- back to the Redis markers alone.
ALTER TABLE public.users DROP COLUMN IF EXISTS sessions_revoked_at;
