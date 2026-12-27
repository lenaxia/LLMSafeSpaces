// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// boot_credential_sweep.go — the boot-time cleanup of stale empty-key
// credentials (the follow-up to #2534).
//
// #2534 stopped PushCredentials from writing {"type":"key","key":""}
// for IRSA-backed providers, and its runtime cleanup deletes the bad
// row on the next secrets reload. That leaves a pod whose opencode
// store ALREADY holds the row and that restarts without a newer batch:
// opencode keeps credentials in its own SQLite DB on the workspace
// PVC, the boot path only writes the pre-boot auth.json (a one-time
// migration source that already skips empty keys), and
// /v1/resync-secrets answers not_modified before applySecretsBatch
// when the batch seq is not newer. Live on workspace 091fa3f6 the row
// survived the restart onto the fixed agentd and kept failing every
// turn with "Missing auth credential: value".
//
// The sweep: once opencode is up (the 2.x generation latch resolved
// and GET /api/credential answering), delete every stored credential
// that is a key credential with an empty key
// (opencode.Client.RemoveEmptyKeyCredentials). It is keyed on the stored
// VALUE, not on the secrets batch: an empty key credential is never
// valid for any provider, the value check needs no batch decryption,
// and it can never reach a credential that has a non-empty key.
//
// No location reload follows the delete. The live 091fa3f6 repair was
// the DELETE alone, #2534's runtime cleanup deletes without a reload,
// and applySecretsBatch's credential path does not dispose either. A
// reload is a dispose-class operation that would abort in-flight turns,
// so the sweep adds no new unattended trigger of one.
//
// Concurrency: each list→delete attempt holds opencodeCredentialWriteMu,
// which every agentd credential push (newCredentialStager) also holds,
// so a secrets push cannot bind a real key to an id between the
// sweep's list and its delete. RemoveEmptyKeyCredentials also
// re-verifies each entry right before deleting it.
//
// Never fatal, never blocks boot: the sweep runs in its own goroutine,
// retries while opencode is still in its boot window, and gives up
// after bootCredentialSweepBound with a warning. main.go's boot
// sequence waits at most bootCredentialSweepReplayWait for it before
// the boot turn replay (so the replay's first LLM call normally sees
// the clean store); readiness is never gated on it.
//
// The 1.x server has no credential list or delete route; its auth
// store is the auth.json file, which writeStagedProvidersToAuthStoreW
// scrubs of empty-key entries at materialize time instead.

import (
	"context"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
)

// The sweep's bound and retry are vars (the restartIdleCheckInterval seam
// pattern) so the real-binary IRSA leg can expire the boot sweep before
// it flips the generation latch (the #2569 shape); production values are
// unchanged.
var (
	// bootCredentialSweepBound caps the whole sweep, including the wait
	// for opencode's generation latch and credential routes. Matches
	// the order of opencode's own boot window; past it the pod keeps
	// booting and the runtime cleanup (#2534) remains the backstop.
	bootCredentialSweepBound = 90 * time.Second
	// bootCredentialSweepRetry is the poll interval while the latch is
	// unresolved or the list/delete fails.
	bootCredentialSweepRetry = 1 * time.Second
)

const (
	// bootCredentialSweepAttemptTimeout bounds one list+delete attempt.
	bootCredentialSweepAttemptTimeout = 10 * time.Second
	// bootCredentialSweepReplayWait is how long main.go's boot sequence
	// waits for the sweep before firing the boot turn replay.
	bootCredentialSweepReplayWait = 5 * time.Second
)

// opencodeCredentialWriteMu serializes agentd's writes to opencode's
// live credential store: every StageCredentials push
// (newCredentialStager) and each boot-sweep list→delete attempt. One
// sweep attempt is bounded by bootCredentialSweepAttemptTimeout, so a
// push waits at most that long.
var opencodeCredentialWriteMu sync.Mutex

// bootCredentialSweeper is the opencode client surface the sweep uses
// (opencode.Client satisfies it).
type bootCredentialSweeper interface {
	RemoveEmptyKeyCredentials(ctx context.Context) ([]string, error)
}

type bootCredentialSweepConfig struct {
	// isV2 reports the process generation latch (agentdServerGeneration).
	isV2 func() bool
	// sweeper is built once the latch reads 2.x.
	sweeper                      func() bootCredentialSweeper
	bound, retry, attemptTimeout time.Duration
	lg                           *zap.Logger
}

// bootCredentialSweepOutcome is what the sweep ended with (for tests
// and the final log line).
type bootCredentialSweepOutcome struct {
	Removed  []string
	Swept    bool // a list succeeded and every matching delete landed
	NotV2    bool // the latch never read 2.x within the bound
	LastErr  error
	Attempts int
}

// runBootCredentialSweep runs the sweep to completion or the bound.
// It never panics the caller and never returns an error: the outcome
// is logged.
func runBootCredentialSweep(ctx context.Context, cfg bootCredentialSweepConfig) bootCredentialSweepOutcome {
	lg := cfg.lg
	if lg == nil {
		lg = zap.NewNop()
	}
	var out bootCredentialSweepOutcome
	deadline := time.Now().Add(cfg.bound)
	var sw bootCredentialSweeper
	for {
		if ctx.Err() != nil {
			out.LastErr = ctx.Err()
			break
		}
		if cfg.isV2() {
			if sw == nil {
				sw = cfg.sweeper()
			}
			out.Attempts++
			removed, err := sweepOnce(ctx, sw, cfg.attemptTimeout)
			out.Removed = append(out.Removed, removed...)
			if err == nil {
				out.Swept = true
				out.LastErr = nil
				break
			}
			out.LastErr = err
		}
		if time.Now().After(deadline) {
			out.NotV2 = !cfg.isV2()
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(cfg.retry):
		}
	}
	switch {
	case out.Swept:
		lg.Info("boot credential sweep: done",
			zap.Strings("removedEmptyKeyCredentials", out.Removed),
			zap.Int("attempts", out.Attempts))
	case out.NotV2:
		lg.Info("boot credential sweep: opencode is not 2.x (or its generation never resolved) — nothing to sweep over HTTP; the 1.x auth.json is scrubbed at materialize",
			zap.Duration("bound", cfg.bound))
	default:
		lg.Warn("boot credential sweep: gave up — a stale empty-key credential may remain until the next secrets reload removes it (non-fatal)",
			zap.Strings("removedEmptyKeyCredentials", out.Removed),
			zap.Int("attempts", out.Attempts),
			zap.Error(out.LastErr))
	}
	return out
}

func sweepOnce(ctx context.Context, sw bootCredentialSweeper, timeout time.Duration) ([]string, error) {
	opencodeCredentialWriteMu.Lock()
	defer opencodeCredentialWriteMu.Unlock()
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return sw.RemoveEmptyKeyCredentials(actx)
}

// startBootCredentialSweep launches the production sweep against the
// local opencode and returns a channel closed when it ends. pi pods
// have no opencode store: the channel is returned closed.
func startBootCredentialSweep(ctx context.Context, getenv func(string) string, password string, lg *zap.Logger) <-chan struct{} {
	done := make(chan struct{})
	if true { // REVERT DEMO (#2540): no boot sweep
		close(done)
		return done
	}
	if harnessIsPi(getenv) {
		close(done)
		return done
	}
	cfg := bootCredentialSweepConfig{
		isV2: agentdServerGeneration.Load,
		sweeper: func() bootCredentialSweeper {
			// getAgentAddr: the local opencode (localhost:AgentPort in
			// production; the seam tests point at a real binary).
			return opencode.NewClient(getAgentAddr(), password, lg,
				opencode.WithServerGeneration(true))
		},
		bound:          bootCredentialSweepBound,
		retry:          bootCredentialSweepRetry,
		attemptTimeout: bootCredentialSweepAttemptTimeout,
		lg:             lg,
	}
	go func() {
		defer close(done)
		runBootCredentialSweep(ctx, cfg)
	}()
	return done
}

// credentialSweepOnGenerationFlip is the onFlip hook main.go and the
// sidecar hand resolveServerGeneration (#2569): a V1 mis-latch that later
// flips to 2.x re-runs the boot sweep, whose own bound expired NotV2.
func credentialSweepOnGenerationFlip(ctx context.Context, getenv func(string) string, password string, lg *zap.Logger) func() {
	return func() { _ = startBootCredentialSweep(ctx, getenv, password, lg) }
}

// waitBootCredentialSweep waits for the sweep at most d.
func waitBootCredentialSweep(ctx context.Context, done <-chan struct{}, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}
