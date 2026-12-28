# CF1 — typed config manifest, derived MCP auto-apply bindings, one notify path

Story `tsk-valiant-bindery-upholds` (CF1, wave 3 of
`session-antientropy/02-consolidation-design.md` §4.1). Design rows 5, 6a,
14 and 18; inventory B gaps G5, G6, G7, G9.

## What changed

1. **`pkg/configplane`** (pure, shared with agentd for CF2):
   `Manifest{WorkspaceID, Rev, Entries[{Kind, Key, Hash, State, RestartClass, Rev}]}`,
   kinds `mcp | credential | allow_dir | prompt | role`, states
   `present | removed`, restart classes `none | reload | restart`.
   `Next(prev, desired, N)` advances the revision by one iff the desired
   set changed; an entry that leaves the set becomes a `removed` record at
   that revision and is kept for N revisions (default 16). No-op builds
   never age a tombstone. `Scope` + `Notifier` (`Changed(ctx, scope)`).
2. **`api/internal/services/configplanesvc`**: `Builder` (sources →
   `Next` → CAS save), `PgStore` on the new `workspace_config_manifests`
   table (migration 000072), sources built from the same reads the pod
   bootstrap uses (`SecretService.WorkspaceManifestEntries` for mcp +
   credential, the allowed-dirs setting, `prompt.ResolveEffective`,
   platform + org agent roles). A failing source aborts the build with
   nothing stored: an incomplete desired set is never revisioned
   (`NoDesiredRemoved`; `NEG_ConfigPartialManifestRemoves` is B-G3).
   `FanOut` is the `Notifier`: queue + coalesce per scope, resolve the
   scope to Active CRs (direct API reads, not the watcher cache), rebuild
   each manifest, notify each pod as its owner. Failures are dropped; the
   reconcile tick is the guarantee.
3. **Derived MCP auto-apply bindings**: `GetWorkspaceMCPServers` and
   `CountWorkspaceMCPServers` read `mcpEffectiveBindingsSQL` = explicit
   rows ∪ rules matched at read time (owner-scope predicates kept).
   `SeedWorkspaceMCPServers` and `BackfillMCPServerAutoApply` are deleted;
   migration 000072 deletes stored `auto` rows (down re-materializes them
   from the rules). Unbind of a rule-derived binding still returns 409.
4. **One notify per writer**: `configWriterRoutes` (server package) lists
   every config-writing route; an engine-level middleware calls
   `Changed` exactly once after a 2xx with the route's scope (a handler
   may narrow it via `configplane.GinScopeKey`: MCP Bind → the body's
   workspace; secret delete → the affected workspaces). The handler-level
   notifies (MCP Bind, SetBindings, DeleteSecret fan-out, env PUT/DELETE)
   are removed so the count is one.

## Evidence

- `pkg/secrets` `TestMCPStoreIntegrationSuite/TestDeleteAutoApplyRule_RemovesDerivedBindingAndQuota`
  and `configplanesvc` `TestIntegration_DeleteAutoApplyRule_LeavesNextManifestAndQuota`
  (criterion 1, real PG16 with all migrations). Revert check: reading
  stored rows again (`b.source_type = 'explicit'` dropped) makes the store
  test fail on "the deleted rule's server leaves the effective set" and
  "no longer counts toward max_mcp_servers_per_workspace".
- `server` `TestConfigWriterRoutes_ExactlyOneNotify` (54 routes × 2xx/4xx/5xx/GET),
  `..._TableMatchesExpectations`, `..._RegisteredAndComplete` (against the
  production router fixture), `TestNewRouter_InstallsConfigPlaneMiddleware`
  (criterion 2). Revert check: dropping the 2xx guard fails 270 assertions.
- `configplanesvc` `TestBuild_AllowedExternalDirectoriesChangeBumpsRev` and
  `TestFanOut_BuildsManifestBeforeNotify` (criterion 3).
- `api/migrations` `TestMigration000072_DerivedAutoBindingsUpAndDown`;
  `hack/migration-idempotent.sh` passes.

## Models

No protocol change to the config plane: CF1 supplies the instance's
`tomb[s]` (the removed record) and its `Probe` (the typed entry state);
`spec/tla/AE_ConfigDelivery.tla` (PR #2628) is unchanged. One obligation
for CF2, recorded here: the model's tombstone is never lost, while the
implementation keeps removed records for N revisions. A converge loop
whose applied revision is older than the oldest retained tombstone must
fall back to a full reconcile (remove everything not present).

## Not in this story

- Applying prompt / role / allow-dir / MCP changes in a running opencode
  (dispose, restart classes, derived `pending_refresh`) — CF2.
- Credential auto-apply bindings are still seeded (stored) at workspace
  create; only MCP auto-apply is derived here.
- `TestSecretsIntegrationPathGate_EveryPGStoreHandlerRunsTheLane` fails on
  `origin/main` already (`admin_workspace_defaults_test.go`); untouched.
