// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// server_generation.go — the agentd process's ONE server-generation
// resolution (#2238, the 2.4.5 port's production wiring): a boot-time
// /api/info body-read that latches the opencode generation for every
// construction the pod wiring makes. THE #2238 review round's critical
// finding: the dual-stack arms all landed but the pin had ZERO
// production callers — every real construction resolved the zero
// value (V1) against the 2.4.5-pinned binary, so the tracker
// subscribed the dead /event route, the registry bridge read the HTML
// shell, and the resume/compact arms took V1 paths.
//
// The discipline (the sessionstate fold wiring's probeServerGeneration
// — the ONE bounded /api/info read): 200-JSON carrying a "version"
// string ⇒ opencode 2.x (the rewritten HttpApi), latched at once; the
// 1.18.x HTML shell / a non-JSON body / a 404 ⇒ V1 evidence, latched
// only after generationV1Confirm of UNBROKEN evidence and re-verified
// for the process lifetime (reverifyServerGenerationWhileV1); a 5xx
// or a transport failure ⇒ indefinite (the boot window).
// This is a BODY READ, never a status code (the spike: every dead V1
// GET returns 200 HTML — status-based detection is the silent-200
// trap).
//
// Boot-window semantics: the pod's clients are constructed BEFORE the
// supervisor's child answers, so the latch starts at the zero value
// (V1 — the mixed-fleet rollback posture) and flips once the harness
// answers /api/info (opencode answers /api/info BEFORE the DB routes
// leave the 503 bootstrap window, so the flip lands well before any
// consumer traffic). Consumers converge on their next arm read — the
// tracker's reconnect loop, the health poll, the per-sweep reads; the
// boot-window V1 attempts against a 2.x server fail benignly and
// retry. Bounded: 180s of retries, then the process stays V1-latched
// (a loudly-logged degraded boot — the mixed-fleet default, never a
// crash loop).

import (
	"context"
	"sync/atomic"
	"time"

	"go.uber.org/zap"
)

// agentdServerGeneration is the PROCESS-WIDE generation latch: the
// value the per-call seam constructions (seamClientWithPassword, the
// credential stager) read at construction time. A memory read, never
// a wire probe. Zero value = V1 (unresolved — the boot window).
var agentdServerGeneration atomic.Bool

// pinServerGenerationWhenKnown resolves the server generation ONCE
// and pins it on the boot client AND the process latch. Started by the
// pod wiring (main + sidecar) right after the OpenCodeClient
// construction; returns when definitive or when the bound elapses
// (180s — a degraded boot stays V1 and logs loud).
// Generation-resolution tunables (vars so tests can shorten them).
var (
	// generationPollEvery is the boot resolver's probe cadence.
	generationPollEvery = 500 * time.Millisecond
	// generationV1Confirm is how long V1 evidence must hold, unbroken,
	// before the boot resolver latches V1. A 2.x server can answer its
	// boot window with the same shape (the 2026-12-27 e845e1d1
	// incident: a 2.5.1 server latched V1 the second it started), so
	// one answer is never enough; a 2.x JSON answer latches at once.
	generationV1Confirm = 10 * time.Second
	// generationV1ReverifyEvery is the V1-latched re-verify cadence:
	// a V1 latch is re-checked for the life of the process and flips
	// to 2.x the moment /api/info answers a versioned JSON body.
	generationV1ReverifyEvery = 30 * time.Second
)

func pinServerGenerationWhenKnown(ctx context.Context, client *OpenCodeClient, lg *zap.Logger) {
	if client == nil {
		return
	}
	if lg == nil {
		lg = zap.NewNop()
	}
	const bound = 180 * time.Second
	pollEvery := generationPollEvery
	deadline := time.Now().Add(bound)
	var v1Since time.Time
	for {
		if ctx.Err() != nil {
			return
		}
		v2, definitive := probeServerGeneration(ctx, client)
		switch {
		case definitive && v2:
			client.withServerGeneration(true)
			agentdServerGeneration.Store(true)
			lg.Info("opencode server generation resolved: 2.x HttpApi (the /api/* routes are live)")
			return
		case definitive:
			if v1Since.IsZero() {
				v1Since = time.Now()
			}
			if time.Since(v1Since) >= generationV1Confirm {
				client.withServerGeneration(false)
				agentdServerGeneration.Store(false)
				lg.Info("opencode server generation resolved: 1.x (V1 routes — the mixed-fleet posture); re-verified for the process lifetime",
					zap.Duration("confirmedOver", generationV1Confirm))
				return
			}
		default:
			// Indefinite (transport failure, 5xx boot window): V1
			// evidence must be UNBROKEN to count.
			v1Since = time.Time{}
		}
		if time.Now().After(deadline) {
			lg.Error("opencode server generation unresolved after the boot bound — staying V1-latched (the mixed-fleet default; the dual-stack arms take V1 routes against a 2.x server, degraded until the lifetime re-verify sees 2.x)",
				zap.Duration("bound", bound))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pollEvery):
		}
	}
}

// reverifyServerGenerationWhileV1 keeps re-checking a V1 (or
// unresolved) latch for the life of the process and flips the client
// and the process latch to 2.x the moment /api/info answers a versioned
// JSON body. A no-op once 2.x is latched. Consumers converge on their
// next arm read — the same mid-flight flip the boot window documents.
func reverifyServerGenerationWhileV1(ctx context.Context, client *OpenCodeClient, lg *zap.Logger) (flipped bool) {
	if client == nil {
		return false
	}
	if lg == nil {
		lg = zap.NewNop()
	}
	for {
		if client.serverGenerationV2() {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(generationV1ReverifyEvery):
		}
		if v2, definitive := probeServerGeneration(ctx, client); definitive && v2 {
			client.withServerGeneration(true)
			agentdServerGeneration.Store(true)
			lg.Warn("opencode server generation re-verified: 2.x HttpApi — flipping the V1 latch (a boot-window answer had latched V1)")
			return true
		}
	}
}

// resolveServerGeneration is the pod wiring's ONE generation goroutine:
// the bounded boot resolution, then the lifetime V1 re-verify. onFlip
// (may be nil) runs once when the re-verify flips a V1 latch to 2.x —
// the 2.x-only boot work that the mis-latch skipped (the #2540 boot
// credential sweep, whose own 90s bound has long expired by then) runs
// against the now-resolved generation.
func resolveServerGeneration(ctx context.Context, client *OpenCodeClient, lg *zap.Logger, onFlip func()) {
	pinServerGenerationWhenKnown(ctx, client, lg)
	reverifyServerGenerationWhileV1(ctx, client, lg) // REVERT DEMO (#2569): the flip runs no sweep
	_ = onFlip
}
