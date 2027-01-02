BEGIN;

ALTER TABLE session_index
    DROP COLUMN IF EXISTS orphaned_at,
    DROP COLUMN IF EXISTS orphan_confirmations;

COMMIT;
