-- Settings audit S6 (F12, F13, F16): remove stored rows for instance
-- settings that were deleted from the schema or became Helm-only
-- projections.
--
--   credentials.autoProvision      — never read; credential seeding is
--                                    unconditional (auto-apply rules).
--   workspace.defaultSecurityLevel — only reached a metric label; the
--                                    isolation knob is the Helm runtimeClass.
--   workflows.maxNodeOutputBytes   — never enforced; node output is
--                                    uncapped by design (ledger item 7b).
--   email.*                        — Helm-only: the mailer reads cfg.Email;
--                                    the settings are statically ReadOnly
--                                    projections pinned at boot, and the
--                                    seed job no longer writes rows for them.
--
-- Every value here was inert, so deleting it changes no behavior. Other
-- keys are untouched.

BEGIN;

DELETE FROM instance_settings
 WHERE key IN (
   'credentials.autoProvision',
   'workspace.defaultSecurityLevel',
   'workflows.maxNodeOutputBytes',
   'email.provider',
   'email.sesRegion',
   'email.fromAddress',
   'email.baseUrl'
 );

COMMIT;
