-- Reverse of 000074: drop the presence harness-generation columns. The
-- chain reconcile's same-generation leg reads NULL as no evidence, so a
-- rollback degrades to the pre-fix behavior.
BEGIN;

ALTER TABLE public.presence_channels DROP COLUMN IF EXISTS harness_generation_started_at;
ALTER TABLE public.presence_channels DROP COLUMN IF EXISTS harness_generation;
ALTER TABLE public.session_presence DROP COLUMN IF EXISTS harness_generation;

COMMIT;
