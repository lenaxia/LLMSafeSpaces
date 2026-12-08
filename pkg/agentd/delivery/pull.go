// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package delivery

// pull.go — the §D1 pull wiring and the seams the core reaches the
// harness's concrete puller/applier through (design 0075 §4.2).
//
// The supervisor is uid-1000 space and must never hold agentdPassword
// or the admin bearer. It presents the workspace password
// (OPENCODE_SERVER_PASSWORD, controller-wired into the main container
// env) — the same §D1 carve-out credential class as /v1/mcp and
// dev-preview — pulling from the sidecar's user mux. The served delta
// is exactly the materialized secrets-env content, i.e. the values
// destined for the child's environ by design; the control socket's
// write-only spawn_env store (A.4 invariant 1) is untouched.

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// Bounded-wait defaults: the sidecar's healthy response time is
// single-digit milliseconds; the bound only absorbs sidecar restarts,
// the mux-bind race at first boot, and momentary unavailability. The
// worst case per spawn is bound+attempt (2.5s: a final attempt may
// start just inside the deadline and run its full attempt timeout) —
// only when the sidecar is down.
const (
	PullBound    = 2 * time.Second
	PullAttempt  = 500 * time.Millisecond
	PullRetryGap = 150 * time.Millisecond
)

// The env-var names of the exec-level test seams and the §D1 credential.
const (
	PullAddrEnvVar    = "LLMSAFESPACES_SPAWN_ENV_PULL_ADDR"
	PullBoundEnvVar   = "LLMSAFESPACES_SPAWN_ENV_PULL_BOUND"
	PullAttemptEnvVar = "LLMSAFESPACES_SPAWN_ENV_PULL_ATTEMPT"
	// CredentialEnvVar is the §D1 credential env (OPENCODE_SERVER_
	// PASSWORD, the same name the pullers and the harness-port bridge
	// read).
	CredentialEnvVar = "OPENCODE_SERVER_PASSWORD"
)

// SpawnEnvPullAddr is the sidecar user-mux address the supervisor pulls
// from. Production keeps the fixed in-pod 4097; the env override is the
// exec-level test seam (same pattern as
// LLMSAFESPACES_CONTROL_SOCKET_ADDR).
func SpawnEnvPullAddr() string {
	if a := os.Getenv(PullAddrEnvVar); a != "" {
		return a
	}
	return fmt.Sprintf("127.0.0.1:%d", agentd.AgentdPort)
}

// SupervisorSpawnCredential resolves the pull credential from the
// supervisor's own container env. Empty is not fatal — it degrades
// loudly with the no_credential reason (the controller guarantees the
// wiring; absence is a bug state that must surface, not block spawn).
func SupervisorSpawnCredential() string {
	return os.Getenv(CredentialEnvVar)
}

// PullBudgets resolves the bounded-wait budgets both spawn pullers (env
// + files — the vars govern the pair; both share this machinery) run
// with. Production keeps the consts above — the sidecar's healthy
// response is single-digit milliseconds on loopback. The env overrides
// are the exec-level test seam: the re-exec'd supervisor harness runs
// on contended CI runners where a multi-MiB staged-manifest read can
// outgrow the in-pod budgets. Guarantee: unparsable, zero, or negative
// values fail OPEN to the defaults — a typo cannot change the budget
// silently. A valid-but-small value DOES narrow (no floor/ceiling); on
// a real pod nothing sets these vars, so unset behavior is
// byte-identical production behavior.
func PullBudgets() (bound, attempt time.Duration) {
	bound, attempt = PullBound, PullAttempt
	if v := os.Getenv(PullBoundEnvVar); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			bound = d
		}
	}
	if v := os.Getenv(PullAttemptEnvVar); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			attempt = d
		}
	}
	return bound, attempt
}

// EnvPuller is the env-family pull seam: one bounded pull of
// /v1/spawn-env. The concrete client stays with the embedding harness
// (cmd/workspace-agentd's spawnEnvPuller satisfies this via one-line
// forwarding methods — the pins construct and mutate the concrete type
// through package-internal fields). Nil in Config disables the family.
type EnvPuller interface {
	// PullBounded fetches the delta within the bounded wait. Success
	// returns the response; failure returns a machine-readable reason
	// code. Permanent failures (unauthorized, no credential) return
	// immediately; transient ones retry until the bound.
	PullBounded(ctx context.Context) (EnvResponse, string, error)
}

// FilesPuller is the file-family pull seam: one bounded pull of
// /v1/spawn-files. Same construction as EnvPuller — one client type,
// two constructors, its own reason-code family.
type FilesPuller interface {
	// PullFilesBounded fetches the file manifest within the bounded
	// wait, reporting the file-family reason codes.
	PullFilesBounded(ctx context.Context) (FilesResponse, string, error)
}

// Applier is the uid-owned file-delivery seam: the embedding harness's
// applier (roots + ledger + sshDir), which writes the pulled manifest
// as THIS uid so every delivered file is owned by the consuming uid.
type Applier interface {
	// Apply delivers the manifest and returns the terminal revision
	// over what was actually written (I4: computed here, never taken
	// from the response Rev). Stale entries (previous ledger − manifest)
	// are removed first — revocation is absence.
	Apply(files []FileEntry) (string, error)
}
