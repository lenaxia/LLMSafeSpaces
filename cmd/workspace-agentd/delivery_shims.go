// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// delivery_shims.go — design 0075 §4.1's forwarding shims (the
// #2252 extraction, tsk-atomic-leopard-mines): the shared delivery
// machinery moved to pkg/agentd/delivery; these one-line forwards keep
// every package-level symbol the pin families reference compiling and
// running BYTE-FOR-BYTE UNTOUCHED — that is the mechanism behind "pins
// stay green UNMODIFIED", and the migration stories
// (delivery-core/opencode, delivery-core/pi) delete these shims as the
// supervisors delegate. The pi migration (design 0075 §6 story 4)
// deleted the first pair: piSupervisor was pullAndApplySpawnFiles'
// last production caller, so that forward and its spawnFilesOutcome
// alias are gone (rev_anchor_test.go's files pin wires the core's
// PullAndApplyFiles directly). The proof story's review round 1
// (lint gate) deleted the second: effectiveDelta — the opencode
// migration's provider routing dropped its last caller (composeChild
// composes the provider's pairs directly), so the dead forward is
// gone; parentPlusDelta keeps its script-exec seam caller.
//
// The concrete client/applier types (spawnEnvPuller, fileDelivery) stay
// in this package: the pin families construct and mutate them through
// package-internal fields (p.bound / fileDelivery{roots: …}), which no
// cross-package definition can honor — so the core reaches them through
// the exported PullBounded/PullFilesBounded/Apply method forwards
// below (the design doc's type-alias mechanism, adapted to method
// shims; the divergence is recorded in the extraction worklog).
//
// NO behavior change rides this file: every forward is a pure rename.

import (
	"context"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd/delivery"
)

// --- type aliases: the wire shapes and the state report carry exported
// fields, so the alias is transparent to the pins (JSON round-trips,
// composite literals, and field reads all resolve identically). ---

type spawnEnvResponse = delivery.EnvResponse
type spawnFilesResponse = delivery.FilesResponse
type spawnFileEntry = delivery.FileEntry
type spawnEnvStateReport = delivery.StateReport

// --- moved consts (the reason codes are the wire vocabulary — frozen;
// the budget/env-var names are the exec-level test seams). ---

const (
	spawnEnvReasonUnavailable  = delivery.ReasonEnvUnavailable
	spawnEnvReasonUnauthorized = delivery.ReasonEnvUnauthorized
	spawnEnvReasonNoCredential = delivery.ReasonEnvNoCredential
	spawnEnvReasonBadResponse  = delivery.ReasonEnvBadResponse
)

const (
	spawnFilesReasonUnavailable  = delivery.ReasonFilesUnavailable
	spawnFilesReasonUnauthorized = delivery.ReasonFilesUnauthorized
	spawnFilesReasonNoCredential = delivery.ReasonFilesNoCredential
	spawnFilesReasonBadResponse  = delivery.ReasonFilesBadResponse
	spawnFilesReasonBadPath      = delivery.ReasonFilesBadPath
)

const (
	spawnEnvPullBound         = delivery.PullBound
	spawnEnvPullAttempt       = delivery.PullAttempt
	spawnEnvPullRetryGap      = delivery.PullRetryGap
	spawnEnvPullAddrEnvVar    = delivery.PullAddrEnvVar
	spawnEnvPullBoundEnvVar   = delivery.PullBoundEnvVar
	spawnEnvPullAttemptEnvVar = delivery.PullAttemptEnvVar
	supervisorCredentialEnv   = delivery.CredentialEnvVar
)

// --- moved functions (pure renames over the shared implementations). ---

func spawnDeltaRev(delta map[string]string) string { return delivery.SpawnDeltaRev(delta) }

func spawnFilesRev(files []spawnFileEntry) string { return delivery.SpawnFilesRev(files) }

func anchoredSpawnRev(anchor, contentHash string) string {
	return delivery.AnchoredSpawnRev(anchor, contentHash)
}

func anchoredPrefix(servedRev string) string { return delivery.AnchoredPrefix(servedRev) }

func parentPlusDelta(parent []string, delta map[string]string) []string {
	return delivery.ParentPlusDelta(parent, delta)
}

func spawnEnvPullAddr() string { return delivery.SpawnEnvPullAddr() }

func supervisorSpawnCredential() string { return delivery.SupervisorSpawnCredential() }

func spawnPullBudgets() (bound, attempt time.Duration) { return delivery.PullBudgets() }

// --- the shared sentinel: ONE instance across the seam, so errors.Is
// classifies an apply refusal identically on both sides. ---

var errBadDeliveryPath = delivery.ErrBadDeliveryPath

// --- method-forwarding shims: the core's seams over the concrete
// harness types (the one-line embedding surface). ---

// PullBounded forwards the env-family pull seam onto the concrete
// client (the pins keep the package-internal pullBounded).
func (p *spawnEnvPuller) PullBounded(ctx context.Context) (delivery.EnvResponse, string, error) {
	return p.pullBounded(ctx)
}

// PullFilesBounded forwards the file-family pull seam.
func (p *spawnEnvPuller) PullFilesBounded(ctx context.Context) (delivery.FilesResponse, string, error) {
	return p.pullFilesBounded(ctx)
}

// Apply forwards the uid-owned applier seam (roots + ledger + sshDir
// stay with this package's fileDelivery).
func (d fileDelivery) Apply(files []spawnFileEntry) (string, error) {
	return d.apply(files)
}
