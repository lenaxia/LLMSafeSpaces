-- 000070: allow the image-factory `npm` extension type
-- (tsk-sober-tanker-mines; api/internal/imagefactory/npm.go).
--
-- A type=npm extension's value is a package-lock.json (v3) that pins one
-- top-level npm package and every transitive dependency by sha512. It is
-- rendered as `npm ci --ignore-scripts` plus `npm audit signatures`. The
-- Go validator (validateNpmLock) is the content gate. This CHECK only
-- widens the type vocabulary that 000013 closed to apt/mise/file.

BEGIN;

ALTER TABLE public.image_factory_extensions
    DROP CONSTRAINT IF EXISTS image_factory_extensions_type_chk;
ALTER TABLE public.image_factory_extensions
    ADD CONSTRAINT image_factory_extensions_type_chk
        CHECK (type IN ('apt', 'mise', 'file', 'npm'));

COMMIT;
