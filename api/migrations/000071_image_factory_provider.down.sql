-- Revert 000071. The provider columns are additive and read by nothing
-- before this migration; gh_run_id (kept, still written for the
-- github-runner path) is untouched. failure_class distinctions
-- (infra/timeout/canceled vs build) collapse into plain status 'failed',
-- which is how pre-000071 code reads every failure.

BEGIN;

DROP INDEX IF EXISTS public.idx_builds_poll;

ALTER TABLE public.image_factory_builds
    DROP CONSTRAINT IF EXISTS image_factory_builds_failure_class_chk;

ALTER TABLE public.image_factory_builds
    DROP COLUMN IF EXISTS verify_pending_since,
    DROP COLUMN IF EXISTS poll_misses,
    DROP COLUMN IF EXISTS next_poll_at,
    DROP COLUMN IF EXISTS deadline_at,
    DROP COLUMN IF EXISTS failure_class,
    DROP COLUMN IF EXISTS logs_url,
    DROP COLUMN IF EXISTS provider_ref,
    DROP COLUMN IF EXISTS provider;

COMMIT;
