--------------------------- MODULE AE_SessionRuntime ---------------------------
(***************************************************************************
 * The SESSION RUNTIME plane's instance of AntiEntropy.tla (consolidation
 * design, tsk-glassy-snorkel-rockets): per-session state other features
 * hang off a session (board claims, subscriptions, inbox asks, the active
 * set, carrier marks) <-> the session's liveness in the session registry.
 *
 *   key s          one consumer entry of one session (Claims: a board
 *                  claim / subscription edge; Asks: an inbox ask record)
 *   auth[s]        the session (or ask) is live in the registry
 *   mir[s]         the consumer entry exists
 *   AuthCreateMirrored  the spawner / SubscribeEntity / the ask projection
 *                  writes the entry for a live session
 *   DeleteRequest  the session delete (identity plane); DeleteEffects =
 *                  the durable session.deleted lifecycle event every
 *                  consumer applies; DeleteEffectsPartial = the event lost
 *                  for this consumer (no consumer today: A-G3, A-G10)
 *   LateWrite      a dead session's late subscribe / re-recorded ask
 *   vis[s]         the hint (harness list, wsstate ACTIVE set, statusz)
 *   Probe          the registry by-id lookup. GoneNeedsTomb: death is
 *                  provable only from the registry's durable tombstone
 *                  (board_death.go:58 treats an absent row as UNKNOWN)
 *
 * Shape: no adoption (the runtime plane never invents claims), one level,
 * no Foreign keys, GoneNeedsTomb, and every death goes through the
 * identity plane (ExternalAuthDelete = FALSE: in the consolidated design
 * the identity reconciler turns every harness-side death it confirms into
 * a registry tombstone, so the runtime plane only ever sees registry
 * deaths); late writers without history.
 ***************************************************************************)
EXTENDS AntiEntropy

CONSTANTS Claims, Asks
ASSUME Claims \subseteq S /\ Asks \subseteq S

\* SAFETY: the orphan reaper never removes the claim / edge / ask of a live
\* session.
NoLiveClaimReaped == NoLiveReap

\* LIVENESS: no claim (or subscription edge) outlives its session.
NoClaimOnDeadSession == ConvergesOn(Claims)

\* LIVENESS: no ask record outlives the harness ask (no zombie re-present /
\* re-notify, B-G12).
NoZombieAsk == ConvergesOn(Asks)

=============================================================================
