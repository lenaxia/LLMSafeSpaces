// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// server_generation.go — the agentd process's boot generation check.
// opencode 1.x support was removed (owner decision 2026-12-31): every
// harness-facing arm speaks the 2.x HttpApi unconditionally (the
// generation verdict is a constant — OpenCodeClient.serverGenerationV2,
// ocAskGeneration), and a 1.x binary is REFUSED at boot with a clear,
// FATAL error instead of the old silent V1 fallback.
//
// The discipline is the ONE bounded /api/info read
// (probeServerGeneration): 200-JSON carrying a "version" string ⇒
// opencode 2.x; the 1.18.x HTML shell / a non-JSON body / a 404 ⇒ 1.x
// evidence; a 5xx or a transport failure ⇒ indefinite (the boot
// window). This is a BODY READ, never a status code (every dead V1 GET
// returns 200 HTML — the silent-200 trap).
//
// 1.x evidence must hold UNBROKEN for generationV1Confirm before the
// refusal fires: a 2.x server can answer its boot window with the same
// shape (the 2026-12-27 e845e1d1 incident — a 2.5.1 server looked 1.x
// the second it started), and a false refusal would crash-loop a
// healthy pod. A 2.x answer ends the check at once.

import (
	"context"
	"time"

	"go.uber.org/zap"
)

// Generation-check tunables (vars so tests can shorten them).
var (
	// generationPollEvery is the boot check's probe cadence.
	generationPollEvery = 500 * time.Millisecond
	// generationV1Confirm is how long 1.x evidence must hold, unbroken,
	// before the boot check refuses the binary.
	generationV1Confirm = 10 * time.Second
	// generationCheckBound caps the boot check: a harness that never
	// answers /api/info within it is a liveness problem the health
	// machinery owns, not a generation verdict — the check gives up
	// (logged) without refusing.
	generationCheckBound = 180 * time.Second
)

// refuseUnsupportedServerGeneration is the pod wiring's boot
// generation check (main + sidecar): it probes /api/info until the
// harness answers definitively, returns quietly on 2.x, and on
// confirmed 1.x evidence logs a FATAL error naming the problem and
// calls exit(1). A pi workspace runs no opencode: the check is a no-op.
func refuseUnsupportedServerGeneration(ctx context.Context, client *OpenCodeClient, getenv func(string) string, lg *zap.Logger, exit func(int)) {
	if client == nil || harnessIsPi(getenv) {
		return
	}
	if lg == nil {
		lg = zap.NewNop()
	}
	deadline := time.Now().Add(generationCheckBound)
	var v1Since time.Time
	for {
		if ctx.Err() != nil {
			return
		}
		v2, definitive := probeServerGeneration(ctx, client)
		switch {
		case definitive && v2:
			lg.Info("opencode server generation: 2.x HttpApi")
			return
		case definitive:
			if v1Since.IsZero() {
				v1Since = time.Now()
			}
			if time.Since(v1Since) >= generationV1Confirm {
				lg.Error("FATAL: opencode 1.x is not supported — the harness's /api/info does not answer as opencode 2.x; upgrade the pinned opencode binary to 2.x (refusing to start)",
					zap.Duration("confirmedOver", generationV1Confirm))
				exit(1)
				return
			}
		default:
			// Indefinite (transport failure, 5xx boot window): 1.x
			// evidence must be UNBROKEN to count.
			v1Since = time.Time{}
		}
		if time.Now().After(deadline) {
			lg.Error("opencode server generation unresolved after the boot bound — /api/info never answered definitively (not a generation refusal; the harness health checks own an unreachable harness)",
				zap.Duration("bound", generationCheckBound))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(generationPollEvery):
		}
	}
}
