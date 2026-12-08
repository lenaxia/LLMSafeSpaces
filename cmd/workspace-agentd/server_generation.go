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
// string ⇒ opencode 2.x (the rewritten HttpApi); anything else (the
// 1.18.x HTML shell, a transport failure, a non-JSON body) ⇒ not-2.x.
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
func pinServerGenerationWhenKnown(ctx context.Context, client *OpenCodeClient, lg *zap.Logger) {
	if client == nil {
		return
	}
	if lg == nil {
		lg = zap.NewNop()
	}
	const (
		pollEvery = 500 * time.Millisecond
		bound     = 180 * time.Second
	)
	deadline := time.Now().Add(bound)
	for {
		if ctx.Err() != nil {
			return
		}
		if v2, definitive := probeServerGeneration(ctx, client); definitive {
			client.withServerGeneration(v2)
			agentdServerGeneration.Store(v2)
			if v2 {
				lg.Info("opencode server generation resolved: 2.x HttpApi (the /api/* routes are live)")
			} else {
				lg.Info("opencode server generation resolved: 1.x (V1 routes — the mixed-fleet posture)")
			}
			return
		}
		if time.Now().After(deadline) {
			lg.Error("opencode server generation unresolved after the boot bound — staying V1-latched (the mixed-fleet default; the dual-stack arms take V1 routes against a 2.x server, degraded: tracker/resume/compact will fail until a restart)",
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
