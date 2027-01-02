------------------------- MODULE AE_WorkspaceLifecycle -------------------------
(***************************************************************************
 * The WORKSPACE LIFECYCLE plane's instance of AntiEntropy.tla (consolidation
 * design, tsk-glassy-snorkel-rockets): the Workspace CR is the source of
 * truth; the pod and the workspaces DB row are its mirrors.
 *
 *   Pods  key      a workspace's pod relation: auth live = the CR wants
 *                  Active; gone = Suspended / Terminated. mir = a running
 *                  pod. DeleteRequest = suspend (spec.suspend), the effect
 *                  is the pod delete; DeleteEffectsPartial = the pod-delete
 *                  error handleSuspending ignores (B-G4) while the phase
 *                  (the tombstone) still reaches Suspended
 *   Rows  key      a workspace's DB-row relation: auth live = the CR
 *                  exists; mir = the live (not soft-deleted) DB row.
 *                  DeleteRequest = the user delete, the effect is the
 *                  fire-and-forget markDeleted (B-G8); AuthDelete = a TTL
 *                  termination the DB never hears of
 *   vis[s]         the watcher's knownPhases / informer cache lists it
 *                  (stale after a 410, B-G14): a hint, never the authority
 *   Probe          a direct CR GET (NotFound is definitive)
 *   Adopt          the controller creates the pod for an Active CR; the
 *                  sweep derives the DB row for a CR that has none (B-G13)
 *
 * Shape: Adopt, one level, no Foreign keys, external CR deletes, no
 * writers besides the create path.
 ***************************************************************************)
EXTENDS AntiEntropy

CONSTANTS Pods, Rows
ASSUME Pods \subseteq S /\ Rows \subseteq S

\* SAFETY: the sweep never deletes the pod or DB row of a live workspace
\* (a stale watcher cache alone must never soft-delete a row).
NoLiveWorkspaceReaped == NoLiveReap

\* LIVENESS: no pod outlives its CR's Active intent (B-G4).
NoOrphanPod == ConvergesOn(Pods)

\* LIVENESS: the DB rows eventually match the CRs in both directions: no
\* ghost row counted by maxWorkspacesPerUser (B-G8), no CR without a row
\* (B-G13).
DBRowMatchesCR == ConvergesOn(Rows) /\ MirrorCompleteOn(Rows)

=============================================================================
