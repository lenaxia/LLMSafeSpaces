-- Revert 000070. Pre-000070 code cannot validate or render a type=npm
-- row (ValidateResolved rejects the type), so the rows are removed. No
-- foreign key references image_factory_extensions; saved configs keep
-- their frozen resolved_values and fail validation exactly as they would
-- under the reverted code.

BEGIN;

DELETE FROM public.image_factory_extensions WHERE type = 'npm';
ALTER TABLE public.image_factory_extensions
    DROP CONSTRAINT IF EXISTS image_factory_extensions_type_chk;
ALTER TABLE public.image_factory_extensions
    ADD CONSTRAINT image_factory_extensions_type_chk
        CHECK (type IN ('apt', 'mise', 'file'));

COMMIT;
