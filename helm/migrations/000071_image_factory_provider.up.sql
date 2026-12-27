-- 000071: image-factory provider seam (image-factory design §3.8, story S2).
--
-- Every build row records WHICH provider ran it and that provider's
-- opaque handle, so the provider-agnostic core (api/internal/imagefactory/
-- buildsvc) can rebuild a provider.BuildHandle from persisted columns
-- alone (an API restart mid-build). The scheduling columns drive the
-- reconciler (a bounded poller over in-flight rows; FOR UPDATE SKIP
-- LOCKED, every replica, no leader election).
--
-- Status mapping (unchanged CHECK, readers unchanged): the TLA+ model's
-- `verifying` = status 'dispatched' + verify_pending_since IS NOT NULL;
-- `canceled` / `timed_out` = status 'failed' + failure_class.
--
--   provider             registered provider name; every pre-existing row
--                        was dispatched by the GitHub Actions path.
--   provider_ref         opaque provider.BuildRef (a batch ARN for
--                        codebuild-ecr; the decimal run id for github-runner).
--   logs_url             admin-only build-log link.
--   failure_class        build | infra | timeout | canceled (US spelling:
--                        the repo's misspell gate rewrites the British form).
--   deadline_at          the core's absolute deadline (NULL = none).
--   next_poll_at         the reconciler's next Status call (poll providers).
--   poll_misses          consecutive ErrBuildNotFound answers (3 → infra).
--   verify_pending_since the multi-arch verify gate is waiting on the
--                        registry (written from story S3b).

BEGIN;

ALTER TABLE public.image_factory_builds
    ADD COLUMN IF NOT EXISTS provider             text NOT NULL DEFAULT 'github-runner',
    ADD COLUMN IF NOT EXISTS provider_ref         text,
    ADD COLUMN IF NOT EXISTS logs_url             text,
    ADD COLUMN IF NOT EXISTS failure_class        text,
    ADD COLUMN IF NOT EXISTS deadline_at          timestamp with time zone,
    ADD COLUMN IF NOT EXISTS next_poll_at         timestamp with time zone,
    ADD COLUMN IF NOT EXISTS poll_misses          integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS verify_pending_since timestamp with time zone;

ALTER TABLE public.image_factory_builds
    DROP CONSTRAINT IF EXISTS image_factory_builds_failure_class_chk;
ALTER TABLE public.image_factory_builds
    ADD CONSTRAINT image_factory_builds_failure_class_chk
        CHECK (failure_class IS NULL OR failure_class IN ('build', 'infra', 'timeout', 'canceled'));

-- Pre-existing github-runner rows: the run id is the provider's BuildRef.
UPDATE public.image_factory_builds
   SET provider_ref = gh_run_id::text
 WHERE provider_ref IS NULL AND gh_run_id IS NOT NULL;

-- The reconciler's claim query: in-flight rows of one provider by due time.
CREATE INDEX IF NOT EXISTS idx_builds_poll
    ON public.image_factory_builds (provider, next_poll_at)
    WHERE status = 'dispatched';

COMMIT;
