-- Reverse of 000074: drop the presence boot-epoch columns. The chain
-- reconcile's same-boot leg reads NULL as no evidence, so a rollback
-- degrades to the pre-fix behavior.
BEGIN;

ALTER TABLE public.presence_channels DROP COLUMN IF EXISTS agentd_booted_at;
ALTER TABLE public.presence_channels DROP COLUMN IF EXISTS agentd_boot_id;
ALTER TABLE public.session_presence DROP COLUMN IF EXISTS agentd_boot_id;

COMMIT;
