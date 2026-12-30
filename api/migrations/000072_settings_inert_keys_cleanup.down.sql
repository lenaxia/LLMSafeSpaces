-- Reverse of 000072: nothing to restore. The deleted rows held inert
-- values (no reader), and an older API binary's boot-time Seed re-inserts
-- schema defaults for every key its schema still declares
-- (InsertInstanceSettingIfMissing). Admin-chosen values for those keys are
-- not recoverable, but they never had an effect.
SELECT 1;
