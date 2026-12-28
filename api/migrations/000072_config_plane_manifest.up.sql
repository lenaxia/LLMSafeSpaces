-- Story CF1 (session-antientropy design 02 §1.1 rows 5/14/18): the
-- config plane's typed desired-state manifest, and derived MCP
-- auto-apply bindings.
--
-- 1. workspace_config_manifests holds the LAST BUILT manifest per
--    workspace: its revision and its entries (present entries plus the
--    `removed` records kept for N revisions — the plane's durable
--    tombstones, design §2.4). The manifest is built from the other
--    tables, never written by a feature; this row only carries the
--    revision counter and the tombstones across builds.
--
-- 2. Auto-apply bindings are DERIVED from mcp_server_auto_apply at read
--    time (pkg/secrets mcpEffectiveBindingsSQL). Stored source_type='auto'
--    rows are no longer read; this migration deletes them so a deleted
--    rule leaves no orphan binding that blocks unbind (409) or counts
--    toward max_mcp_servers_per_workspace (inventory B-G7). Explicit
--    bindings are untouched.

BEGIN;

CREATE TABLE IF NOT EXISTS public.workspace_config_manifests (
    workspace_id uuid NOT NULL PRIMARY KEY
        REFERENCES public.workspaces(id) ON DELETE CASCADE,
    rev          bigint NOT NULL CHECK (rev > 0),
    entries      jsonb NOT NULL DEFAULT '[]'::jsonb,
    updated_at   timestamp with time zone NOT NULL DEFAULT now()
);

DELETE FROM public.mcp_server_bindings WHERE source_type = 'auto';

COMMIT;
