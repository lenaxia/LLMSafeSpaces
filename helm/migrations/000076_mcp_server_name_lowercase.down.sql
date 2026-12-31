-- Reverse of 000076: restore 000012's mixed-case name CHECK. The lowercase
-- backfill is not reverted (the original casing is not recorded, and every
-- lowercased name satisfies the restored CHECK). NOT VALID because a name
-- the 000076 set allows but 000012's does not (a leading underscore, a dot)
-- may exist by now; such rows are kept and the old rule binds new writes.
ALTER TABLE public.mcp_servers DROP CONSTRAINT IF EXISTS mcp_servers_name_check;
ALTER TABLE public.mcp_servers ADD CONSTRAINT mcp_servers_name_check
    CHECK ((name ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$'::text)) NOT VALID;
