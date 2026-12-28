-- Revert 000072. Pre-000072 code reads ONLY stored bindings, so the
-- derived auto-apply bindings are re-materialized as source_type='auto'
-- rows with the same owner-scope predicate the read path derives them
-- with (rule in scope of its server's owner; binding in scope of the
-- workspace). ON CONFLICT keeps an existing explicit binding explicit.

BEGIN;

INSERT INTO public.mcp_server_bindings (server_id, workspace_id, source_type)
SELECT DISTINCT maa.server_id, w.id, 'auto'
FROM public.mcp_server_auto_apply maa
JOIN public.mcp_servers s ON s.id = maa.server_id AND s.enabled = true
JOIN public.workspaces w ON w.deleted_at IS NULL
WHERE (
        s.owner_type = 'admin'
        OR (s.owner_type = 'user' AND maa.target_type = 'user' AND maa.target_id = s.owner_id)
        OR (s.owner_type = 'org' AND maa.target_type = 'org' AND maa.target_id = s.owner_id)
      )
  AND (
        maa.target_type = 'all'
        OR (maa.target_type = 'user' AND maa.target_id = w.user_id)
        OR (maa.target_type = 'org' AND maa.target_id = w.org_id::text)
      )
ON CONFLICT (server_id, workspace_id) DO NOTHING;

DROP TABLE IF EXISTS public.workspace_config_manifests;

COMMIT;
