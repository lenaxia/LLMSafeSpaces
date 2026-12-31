-- 000077_mcp_server_name_lowercase (#2759, tsk-crystal-bloom-refrains)
--
-- One MCP server name charset: validation.ValidateSecretName's lowercase-only
-- set — the rule agentd's materializer applies. 000012's CHECK accepted mixed
-- case ([a-zA-Z0-9][a-zA-Z0-9_-]{0,62}), so a server named "LiteLLM" passed the
-- API and the DB and was then silently skipped in the pod (init-container log
-- only, no audit row).
--
-- 1. Backfill: lowercase every mixed-case name whose lowercased form collides
--    with no other row in the same scope (owner_type, owner_id — the
--    mcp_servers_owner_name_uniq key). A colliding row is LEFT AS-IS and
--    reported: one RAISE WARNING per row (id, scope, name, the conflicting
--    ids) in the migration output and the Postgres server log. Such a row is
--    then skipped at batch build with an mcp_name_invalid audit row until an
--    operator renames or deletes it.
-- 2. Tighten mcp_servers_name_check to the same set. Every lowercased 000012
--    name is in it; only collision leftovers are not, so the CHECK is added
--    NOT VALID (enforced on every INSERT/UPDATE from now on) and VALIDATEd
--    when no leftover remains.
--
-- The SQL set mirrors api/internal/handlers validateMCPServerName:
-- ValidateSecretName (^[a-z0-9._-]+$, no leading dot or hyphen) bounded at
-- the pre-existing 63-character width.

DO $$
DECLARE
    r record;
    collisions int := 0;
    lowered int;
BEGIN
    FOR r IN
        SELECT m.id, m.owner_type, m.owner_id, m.name,
               (SELECT string_agg(o.id::text || ' (' || o.name || ')', ', ' ORDER BY o.id)
                  FROM public.mcp_servers o
                 WHERE o.owner_type = m.owner_type AND o.owner_id = m.owner_id
                   AND o.id <> m.id AND lower(o.name) = lower(m.name)) AS conflicts
          FROM public.mcp_servers m
         WHERE m.name <> lower(m.name)
         ORDER BY m.owner_type, m.owner_id, m.name
    LOOP
        IF r.conflicts IS NOT NULL THEN
            collisions := collisions + 1;
            RAISE WARNING 'mcp_servers name backfill collision: id=% scope=%/% name=% conflicts with %; row left unchanged (rename or delete it)',
                r.id, r.owner_type, r.owner_id, r.name, r.conflicts;
        END IF;
    END LOOP;

    UPDATE public.mcp_servers m
       SET name = lower(m.name)
     WHERE m.name <> lower(m.name)
       AND NOT EXISTS (
           SELECT 1 FROM public.mcp_servers o
            WHERE o.owner_type = m.owner_type AND o.owner_id = m.owner_id
              AND o.id <> m.id AND lower(o.name) = lower(m.name));
    GET DIAGNOSTICS lowered = ROW_COUNT;

    RAISE NOTICE 'mcp_servers name backfill: % row(s) lowercased, % collision(s) left unchanged', lowered, collisions;
END $$;

ALTER TABLE public.mcp_servers DROP CONSTRAINT IF EXISTS mcp_servers_name_check;
ALTER TABLE public.mcp_servers ADD CONSTRAINT mcp_servers_name_check
    CHECK ((name ~ '^[a-z0-9_][a-z0-9._-]{0,62}$'::text)) NOT VALID;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM public.mcp_servers WHERE name !~ '^[a-z0-9_][a-z0-9._-]{0,62}$') THEN
        ALTER TABLE public.mcp_servers VALIDATE CONSTRAINT mcp_servers_name_check;
    END IF;
END $$;
