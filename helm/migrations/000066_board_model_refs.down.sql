-- 000066_board_model_refs (down) — remove the #2307 board model
-- hierarchy's storage schema: the project-tier config key leaves the
-- CHECK vocabulary, and the three nullable columns drop (no dependent
-- objects — safe drops).
--
-- Stored 'model' config rows MUST be deleted before the constraint is
-- rebuilt without 'model' — a CHECK swap validates existing rows, so
-- leaving them would fail the ALTER. Deleting them here (rather than
-- documenting a manual step, the 000056 note) keeps the down executable
-- end-to-end; the keys being removed are exactly the data being
-- rolled back.

BEGIN;

DELETE FROM public.board_project_config_overrides
WHERE key = 'model';

ALTER TABLE public.board_project_config_overrides
    DROP CONSTRAINT IF EXISTS board_project_config_overrides_key_check;
ALTER TABLE public.board_project_config_overrides
    ADD CONSTRAINT board_project_config_overrides_key_check
    CHECK (key = ANY (ARRAY['reviewColumn'::text, 'autoAssignReviewer'::text,
                           'stagePersonas'::text, 'wrapUpReviewer'::text]));

ALTER TABLE public.tasks    DROP COLUMN IF EXISTS model_ref;
ALTER TABLE public.epics    DROP COLUMN IF EXISTS model_ref;
ALTER TABLE public.projects DROP COLUMN IF EXISTS creator_model_ref;

COMMIT;
