// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc

import (
	"context"
	"errors"
	"time"

	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory"
	"github.com/lenaxia/llmsafespaces/api/internal/imagefactory/provider"
)

// ReconcileStore is the reconciler's store. Satisfied by *database.Service.
type ReconcileStore interface {
	TransitionStore
	// ClaimDueBuilds claims (FOR UPDATE SKIP LOCKED, lease by bumping
	// next_poll_at) up to limit dispatched builds of providerName whose
	// poll (or pending verification: MarkBuildVerifyPending schedules
	// next_poll_at) or deadline is due at now.
	ClaimDueBuilds(ctx context.Context, providerName string, now time.Time, lease time.Duration, limit int) ([]imagefactory.Build, error)
	// SetBuildPollState records a non-terminal Status outcome, or a
	// verification deferred again.
	SetBuildPollState(ctx context.Context, buildID string, nextPollAt time.Time, misses int) error
	// ListStaleForeignBuilds lists dispatched builds of any provider other
	// than activeProvider that started before startedBefore.
	ListStaleForeignBuilds(ctx context.Context, activeProvider string, startedBefore time.Time, limit int) ([]imagefactory.Build, error)
}

// Reconciler tunables.
const (
	// BatchLimit caps one claim (the BatchGetBuildBatches id cap).
	BatchLimit = 100
	// ClaimLease is how long a claimed row is hidden from other replicas
	// while this one calls the provider.
	ClaimLease = 2 * time.Minute
	// MaxStatusMisses consecutive ErrBuildNotFound answers fail the
	// build as infra (design §3.3).
	MaxStatusMisses = 3
	// TransientBackoff multiplies PollInterval after an ErrTransient (or
	// any unclassified) Status error.
	TransientBackoff = 4
	// DeadlineTick is the tick for a push provider that only enforces
	// deadlines.
	DeadlineTick = 30 * time.Second
	// MinForeignGrace is the floor of the provider-switch grace period:
	// rows of a non-active provider are left alone for
	// 2 × max(MaxBuildDuration, MinForeignGrace) after started_at.
	MinForeignGrace = 2 * time.Hour
)

// Foreign-provider failure reason (design §3.5).
const reasonProviderChanged = "provider changed while in flight"

// Reconciler is the bounded poller over in-flight rows (design §3.5).
// Every replica runs one; FOR UPDATE SKIP LOCKED partitions the due set
// and the guarded transitions arbitrate any overlap, so no leader
// election is needed.
type Reconciler struct {
	svc   *Service
	store ReconcileStore
	now   func() time.Time
}

// NewReconciler binds a reconciler to svc's provider and store st.
func (s *Service) NewReconciler(st ReconcileStore) *Reconciler {
	return &Reconciler{svc: s, store: st, now: s.now}
}

// Active reports whether the reconciler has any work for the provider:
// it polls (CompletionPoll) or enforces a core deadline
// (MaxBuildDuration > 0). Either way it also retries pending
// verifications (verify_pending_since, design §3.5 step 2). A push-only
// provider with no deadline makes it inert: Run returns at once and Tick
// makes no Status call and no store query. No registered provider has
// that shape any more — github-runner got its 45m deadline in story S3b,
// because the model shows push-only without a deadline violates
// EveryBuildTerminates (NEG_PushNoDeadline), and a pending verification
// needs that bound too.
func (r *Reconciler) Active() bool {
	caps := r.svc.p.Capabilities()
	return caps.Completion.Has(provider.CompletionPoll) || caps.MaxBuildDuration > 0
}

// Interval is the tick period: the provider's PollInterval when it polls,
// DeadlineTick otherwise.
func (r *Reconciler) Interval() time.Duration {
	caps := r.svc.p.Capabilities()
	if caps.Completion.Has(provider.CompletionPoll) && caps.PollInterval > 0 {
		return caps.PollInterval
	}
	return DeadlineTick
}

// Run ticks until ctx is done. It returns immediately when !Active().
func (r *Reconciler) Run(ctx context.Context) {
	if !r.Active() {
		if r.svc.logger != nil {
			r.svc.logger.Info("image-factory reconciler inert (push-only provider, no deadline)",
				"provider", r.svc.p.Name())
		}
		return
	}
	interval := r.Interval()
	if r.svc.logger != nil {
		r.svc.logger.Info("image-factory reconciler started", "provider", r.svc.p.Name(), "interval", interval.String())
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil && r.svc.logger != nil {
			r.svc.logger.Error("image-factory reconciler tick failed", err, "provider", r.svc.p.Name())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one reconciler pass: claim due rows (deadline or poll) and
// reconcile each, then fail stale rows of a non-active provider. It
// returns the first store error; per-row provider errors are absorbed
// (logged and backed off) so one bad row never starves the batch.
func (r *Reconciler) Tick(ctx context.Context) error {
	if !r.Active() {
		return nil
	}
	now := r.now()
	name := r.svc.p.Name()
	rows, err := r.store.ClaimDueBuilds(ctx, name, now, ClaimLease, BatchLimit)
	if err != nil {
		return err
	}
	var firstErr error
	for _, b := range rows {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.reconcile(ctx, b, now); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := r.sweepForeign(ctx, now); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// reconcile handles one claimed row: the deadline first (the model's
// Timeout: Cancel, then the guarded timed_out transition — it also bounds
// a verification the registry never lets finish), then a pending
// verification (the model's Verify; no Status call: the backend already
// reported success), then one Status call for a poll provider.
func (r *Reconciler) reconcile(ctx context.Context, b imagefactory.Build, now time.Time) error {
	if !b.Open() {
		return nil
	}
	caps := r.svc.p.Capabilities()
	if b.DeadlineAt != nil && !now.Before(*b.DeadlineAt) {
		if err := r.svc.p.Cancel(ctx, r.svc.Handle(b)); err != nil && r.svc.logger != nil {
			r.svc.logger.Warn("image-factory: cancel on deadline failed (best-effort)", "build", b.ID, "error", err.Error())
		}
		return r.svc.applyClassedFailure(ctx, r.store, b, provider.ClassTimeout, "")
	}
	if b.VerifyPendingSince != nil {
		deferred, err := r.svc.verify(ctx, r.store, b, "")
		if err != nil || !deferred {
			return err
		}
		return r.store.SetBuildPollState(ctx, b.ID, now.Add(r.svc.verifyRetryInterval()), b.PollMisses)
	}
	if !caps.Completion.Has(provider.CompletionPoll) {
		return nil
	}
	obs, err := r.svc.p.Status(ctx, r.svc.Handle(b))
	switch {
	case err == nil && obs.Terminal():
		return r.svc.apply(ctx, r.store, b, obs)
	case err == nil:
		return r.store.SetBuildPollState(ctx, b.ID, now.Add(caps.PollInterval), 0)
	case errors.Is(err, provider.ErrBuildNotFound):
		misses := b.PollMisses + 1
		if misses >= MaxStatusMisses {
			return r.svc.applyClassedFailure(ctx, r.store, b, provider.ClassInfra, "build not found by the provider")
		}
		return r.store.SetBuildPollState(ctx, b.ID, now.Add(caps.PollInterval), misses)
	default:
		if r.svc.logger != nil {
			r.svc.logger.Warn("image-factory: status poll failed; backing off", "build", b.ID, "error", err.Error())
		}
		return r.store.SetBuildPollState(ctx, b.ID, now.Add(TransientBackoff*caps.PollInterval), b.PollMisses)
	}
}

// sweepForeign fails in-flight rows of a provider that is no longer
// active once they are older than the grace period: nothing can observe
// them any more, so this bounds a provider switch.
func (r *Reconciler) sweepForeign(ctx context.Context, now time.Time) error {
	grace := r.svc.p.Capabilities().MaxBuildDuration
	if grace < MinForeignGrace {
		grace = MinForeignGrace
	}
	rows, err := r.store.ListStaleForeignBuilds(ctx, r.svc.p.Name(), now.Add(-2*grace), BatchLimit)
	if err != nil {
		return err
	}
	var firstErr error
	for _, b := range rows {
		if err := r.svc.applyClassedFailure(ctx, r.store, b, provider.ClassInfra, reasonProviderChanged); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
