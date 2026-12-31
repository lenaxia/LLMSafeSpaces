-- 000075_users_sessions_revoked_at (tsk-level-zinc-thirsts)
--
-- A DURABLE per-user session-revocation epoch. RevokeAllUserSessions
-- (password reset, OWASP: a reset must invalidate every session) writes
-- NOW() here first; the auth middleware's per-request user lookup rejects
-- any JWT whose issue time is at or before it. Before this, revocation was
-- only Redis "revoked" markers: a Redis read error at reset time, a
-- 50-entry tracking cap, a lost concurrent tracking write, or eviction of
-- the markers under memory pressure each left a stolen JWT valid.
--
-- NULL = never revoked (every existing row). Additive and nullable, so the
-- column is invisible to a pre-upgrade binary.

ALTER TABLE public.users ADD COLUMN IF NOT EXISTS sessions_revoked_at TIMESTAMPTZ NULL;
