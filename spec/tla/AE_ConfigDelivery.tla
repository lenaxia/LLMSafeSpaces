--------------------------- MODULE AE_ConfigDelivery ---------------------------
(***************************************************************************
 * The CONFIG DELIVERY plane's instance of AntiEntropy.tla (consolidation
 * design, tsk-glassy-snorkel-rockets): the per-workspace typed desired-
 * state manifest (MCP bindings, credential entries, allowed-dirs / prompt /
 * roles) <-> the rendered agent-config.json + harness credential store <->
 * what the RUNNING opencode has loaded.
 *
 *   key s          one manifest entry (an MCP server binding; a provider
 *                  credential entry; an allow-pattern)
 *   auth[s]        the desired manifest (Postgres): live = desired present,
 *                  gone = removed / unbound / revoked
 *   mir[s]         the entry is rendered in the pod (file / store)
 *   eff[s]         the entry is LOADED in the running opencode
 *   vis[s]         the delivered manifest batch carries the entry (a
 *                  partial batch is the zero-provider resync, B-G3)
 *   tomb[s]        the manifest's explicit removal record
 *   conv           CRD status.secretsDelivery reports applied == desired
 *   AuthCreate     bind / add (no notify); AuthCreateMirrored = bind whose
 *                  notify applied the file at once; AuthDelete = unbind /
 *                  delete / disable with no notify (B-G6); AuthReset = the
 *                  last provider removed (B-G2: no stager call at all);
 *                  DeleteRequest/Effects = the delete path that notifies and
 *                  applies; Reload = the manual POST /agent/reload or a pod
 *                  restart; ApplyRestart = the loop's own dispose / reload
 *   Probe          a removal needs the entry's authoritative removal state
 *                  (a typed manifest carries removals explicitly); absence
 *                  from a delivered batch is only a hint
 *
 * Shape: Adopt (the loop applies desired entries), TwoLevel (file vs
 * loaded), no Foreign keys, the authority can change outside the delete
 * path, no late or arbitrary writers.
 ***************************************************************************)
EXTENDS AntiEntropy

\* SAFETY: the loop never removes an entry that is still desired (the
\* zero-provider resync deleting agent-config.json, B-G3, is this class).
NoDesiredRemoved == NoLiveReap

\* SAFETY: the loop never reports converged while a removed entry is still
\* loaded in the running harness (today: restartRequired is dropped at
\* cmd/workspace-agentd/secrets.go:1325 and the report is file-level, B-G1).
RemovedNeverLive == ReportedImpliesEffectClean

\* LIVENESS: a removed entry eventually leaves the file, the store and the
\* process (MCP server + its secrets, B-G1; a dead credential entry, B-G2,
\* which relay-only reduces to hygiene).
RemovedEntryEventuallyGone == EffectEventuallyClean

\* LIVENESS: a desired entry eventually reaches the running harness.
DesiredEventuallyLoaded == MirrorCompleteOn(S)

=============================================================================
