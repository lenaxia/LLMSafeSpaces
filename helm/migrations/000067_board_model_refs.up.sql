-- 000067_board_model_refs — the #2307 board model hierarchy's STORAGE
-- schema (design 0077 §2.1): the story/epic model-ref override columns,
-- the project creator-model snapshot column, and the project-tier
-- `model` config key (the 000042/000049/000056 grow-the-vocabulary
-- discipline).
--
-- Columns (all nullable text, storing the QUALIFIED "provider/model"
-- string in the persisted-selection form — the workspace CRD's
-- defaultModel encoding; the split is always on the FIRST "/" — and a
-- bare flat id when no provider rode the value):
--
--   tasks.model_ref          — the story's OWN override (the chain's
--                              first level)
--   epics.model_ref          — the epic's OWN override (the chain's
--                              second level)
--   projects.creator_model_ref — the R1 snapshot: captured ONCE at
--                              project create from the creating
--                              session's current model (the ONE writer
--                              is Service.CreateProject via the
--                              SessionModelReader seam); live-follow is
--                              deliberately rejected — the column never
--                              drifts after create
--
-- Config key: board_project_config_overrides' key CHECK grows 'model'.
-- board_config_defaults (the USER tier) is deliberately UNTOUCHED —
-- model is project-only, the defaultWorkerSlots asymmetry mirrored (a
-- user-tier model key has no level in the resolution chain
-- story.model → epic.model → project.model → creator-snapshot to feed;
-- SetUserBoardConfig refuses it and this physical floor matches).
--
-- No backfill: pre-feature rows resolve through the chain's
-- creator-snapshot level with a NULL snapshot (the §1.1 REST-era
-- posture — an explicit project-level set covers them).

BEGIN;
ALTER TABLE public.tasks    ADD COLUMN IF NOT EXISTS model_ref text;         -- the story's OWN override
ALTER TABLE public.epics    ADD COLUMN IF NOT EXISTS model_ref text;         -- the epic's OWN override
ALTER TABLE public.projects ADD COLUMN IF NOT EXISTS creator_model_ref text; -- R1 snapshot (ONE writer: CreateProject)

-- The project-tier config key: relax board_project_config_overrides' key CHECK
-- (the 000042/000049/000056 grow-the-vocabulary discipline). board_config_defaults
-- (the USER tier) is deliberately UNTOUCHED — model is project-only, the
-- defaultWorkerSlots asymmetry mirrored (a user-tier model key has no level in the
-- chain to feed; the service refuses it and the physical floor matches).
ALTER TABLE public.board_project_config_overrides
    DROP CONSTRAINT IF EXISTS board_project_config_overrides_key_check;
ALTER TABLE public.board_project_config_overrides
    ADD CONSTRAINT board_project_config_overrides_key_check
    CHECK (key = ANY (ARRAY['reviewColumn'::text, 'autoAssignReviewer'::text,
                           'stagePersonas'::text, 'wrapUpReviewer'::text, 'model'::text]));
COMMIT;
