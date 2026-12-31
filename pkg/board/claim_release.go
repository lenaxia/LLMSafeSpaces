// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// The claim-release fragments: the ONE spelling of "this write ends the
// claim". Every UPDATE in pkg/board that clears claim_token composes one
// of these three; claim_release_scan_test.go fails the build of any raw
// claim_token=NULL outside this file (the allowlist is this file alone).
//
// They differ ONLY in the recorded identity columns — every other
// claim-episode column clears the same way everywhere:
//
//   - token + lease: the claim itself;
//   - claim_persona: the claim's provenance (persona.go: "every
//     token-clearing write sets it NULL", migration 000050);
//   - claim_incremented_attempts: the claim's attempt-accounting flag
//     (a write that reads it — the throttle/breaker rollback — reads the
//     OLD value in the same SET, Postgres semantics);
//   - the lease-nudge ladder (nudge_id, nudged_at, last_heartbeat_at,
//     busy_renews, no_advance_renews): episode state, reset by every
//     mint anyway (engine.go's claim mint, personaClaimSQL, bounceTx);
//   - the typed wait (wait_on, wait_reason): migration 000060 — a wait is
//     a claim-holder's declaration and never outlives the claim.
//
// Which identity variant a site uses is the intentional difference:
//
//   - claimReleaseSQL: the claimant is gone and nothing downstream needs
//     its identity — backlog requeues, failure terminals, rearm, adoption.
//   - claimReleaseKeepImplementerSQL: the live claimant (assignee) is gone
//     but implementer_session is the review-affinity input (#1959: the
//     bounce and the requeue re-dispatch target the original
//     implementer) — reviewer lapses, phantom/quota/resume reaps (rows
//     that may be in_review), adoption's in_review clear. A write that
//     REWRITES implementer_session itself (the requeue's affinity
//     capture) composes this variant and sets it explicitly.
//   - claimEndSQL: identity RETAINED — forward exits whose row keeps its
//     history (→in_review captures implementer_session=assignee_session;
//     →done keeps both as the archive record), and the unclaimed
//     in_review convergence.
//
// pending_input / pending_origin are NOT claim columns (a human wait
// keeps its token, 000050) and stay explicit at each site.
const claimEndSQL = `claim_token=NULL, lease_expires_at=NULL, claim_persona=NULL, claim_incremented_attempts=false,
	nudge_id=NULL, nudged_at=NULL, last_heartbeat_at=NULL, busy_renews=0, no_advance_renews=0,
	wait_on=NULL, wait_reason=NULL`

// claimReleaseKeepImplementerSQL — claimEndSQL plus the live claimant's
// stamp cleared; implementer_session (review affinity) survives.
const claimReleaseKeepImplementerSQL = claimEndSQL + `, assignee_session=NULL`

// claimReleaseSQL — the full release: claimEndSQL plus both recorded
// identities cleared.
const claimReleaseSQL = claimReleaseKeepImplementerSQL + `, implementer_session=NULL`
