// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// failure_episode_gate.go — the per-episode failure-accounting gate (the
// 2026-12-20 pickup-starvation storm's accounting half). The storm's live
// data: the #2420 stories parked at failure_count=6 against attempts=3 —
// two counts per claim episode. The proven chain: the phantom reap clears
// a live claim whose owner is a registry ghost (claim token, lease,
// assignee — but the row STAYS in_progress with lease NULL), and RC1's
// lapse arm matches `lease_expires_at IS NULL` the very next sweep — two
// #1813 accounting writes for one claim episode.
//
// THE CENSUS (the truthful claim, never an "every arm" overclaim): FOUR
// arms compose their accounting columns through one predicate — the arms
// that can fire on a row ALREADY counted this episode, i.e. the storm's
// own chain: RC1's lapse reclaim (reconciler.go), the persona lapse
// (reconciler.go), the phantom reap (phantom_reap.go), depose's requeue
// (depose.go). Four further increment sites stay UNGATED — the chain's
// first-writer or terminal arms, each the count the gate defers to
// rather than a clone of it: the resume-reap (resume_reconcile.go), the
// wedge's escalation park (reconciler.go), the failed terminal
// (stage.go), the nudge-failure reclaim (reconciler.go) — named here so
// the census is what a future clone starts from.
//
// THE ANSWERED GATE (2026-12-29, tsk-salted-hurdle-covers —
// verdict_refusal.go): the three arms that can take an in_review
// reviewer claim (the phantom reap, the persona lapse, the resume reap)
// compose a SECOND gate beside this one — a claim that already answered
// with a recorded-but-refused verdict counts nothing (formal leg:
// FailureAccounting.tla's AnsweredNeverStrikes, born-red
// NEG_AnsweredStrike).
//
//	failure_count   = failure_count + (CASE WHEN <gate> THEN 1 ELSE 0 END)
//	last_failure_at = now()
//	cooldown_until  = (CASE WHEN <gate> THEN now()+backoff ELSE cooldown_until END)
//
// The gate: the episode's FIRST failure is the one whose last_failure_at
// predates the claim's MINT clock — COALESCE(last_progress_at,
// stage_entered_at), the same mint-age anchor the phantom scan reads
// (every mint site writes last_progress_at — the engine grant, the
// manual start, the bounce, the pending resume, the persona re-arm, the
// drift re-entry — and rearm resets last_failure_at with the count).
//
// The requeue columns always land: a same-episode second arm requeues the
// row WITHOUT a second count, restoring the failure_count ≤ attempts
// invariant (one episode, one count). The predicate reads the row's own
// columns at write time — atomic under the row lock, no scan-side
// snapshot to race, and the first arm of any fresh episode can never
// gate (its last_failure_at is the prior episode's, older than the mint;
// NULL on a never-failed row).
//
// The audit channel rides the same write: every gated UPDATE carries
// `RETURNING failure_count`, and the arm's reclaim event, LeaseEvent,
// and log report that returned value — the ROW's own post-write count,
// never a scan-side `failures+1` guess. A gate-suppressed requeue
// reports the REAL count (the lease_events.go contract: FailureCount is
// the count as of the decision, AFTER the increment); the audit channel
// can never re-mint the storm's 2-counts shape the row no longer holds
// (pinned born-red: TestFailureEpisode_AuditChannelReportsTheRealCount).

// failureEpisodeFirstFailure is the episode's first-failure predicate —
// TRUE exactly when the row's last failure predates the current claim's
// mint, i.e. this arm's write would be the episode's first count.
const failureEpisodeFirstFailure = `last_failure_at IS NULL OR last_failure_at < COALESCE(last_progress_at, stage_entered_at)`

// failureEpisodeCountSQL is the gated increment expression.
const failureEpisodeCountSQL = `failure_count=failure_count + (CASE WHEN ` + failureEpisodeFirstFailure + ` THEN 1 ELSE 0 END)`

// failureEpisodeCooldownSQL is the gated backoff expression for the
// statement whose backoff seconds ride parameter $N. A gated (same-
// episode) arm preserves the first arm's cooldown — the episode parks
// once, on its real count.
func failureEpisodeCooldownSQL(n string) string {
	return `cooldown_until=(CASE WHEN ` + failureEpisodeFirstFailure + ` THEN now()+make_interval(secs=>` + n + `::float8) ELSE cooldown_until END)`
}
