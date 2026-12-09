// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package delivery is the harness-neutral secret-delivery core (design
// 0075, the #2252 extraction): the spawn-time pull machinery both
// harness supervisors (opencode's managedProcAdapter, pi's
// piSupervisor) previously carried as hand-translated twins — the twins
// were ~90% identical and the remaining 10% is where #2226 and #2245
// lived (each translation silently dropped semantics the other arm had
// only by accident of construction).
//
// The embedding contract: a supervisor embeds a Core and implements
// exactly ONE harness-specific line — where the env provider's
// effective pairs land in the child exec — plus, if its child must
// never receive a credential its parent env deliberately carries, the
// BoundaryDropKeys declaration. Everything else — the pull+apply
// chains, the latches, the ledger-driving applier seam, the rev
// arithmetic, the state report, the push slot — is the core's:
//
//   - AtBoot: the boot FILES pass (before any boot-attach child and
//     before the socket can report state; a lost race heals at the next
//     child build or the sidecar's refresh_files).
//   - BeforeChildSpawn: BOTH pulls before every child build — files
//     first, then env (the #2226 ordering, design 0075 §5.1's ruling).
//   - OnResync: the control-socket refresh_files live-reload path.
//   - EnvProvider: the child-build env seam (parent-wins conflict
//     resolution, the boundary drop, the derived rev).
//   - SetSpawnEnv: the legacy control-socket push slot.
//   - StateReport/SnapshotDelta/CredentialGatePeek: the read side.
//
// Semantics frozen byte-identical to the merged arms (the pin families
// in cmd/workspace-agentd are the testimony): parent-wins conflict
// resolution (#2245 r1); the I4 derived-rev contract — SpawnedRev is
// terminal verification, the served Rev's anchor PREFIX is the only
// segment taken from the server, the content hash is always recomputed
// at child build over the delta that actually lands (#2245 r2);
// revocation-on-empty — a successful pull with an empty delta becomes
// current and the revocation build records the derived empty rev
// (#2245 r3, I12); the password boundary drop before the rev
// computation (#2245 r4); the typed degrade latches with
// reason-change-only transition logging (I10/I13); memory-only state
// (I7 — no PVC, no logs of values, no socket read-back).
//
// The concrete puller client and the uid-owned applier stay with the
// embedding harness (cmd/workspace-agentd): the pin families construct
// and mutate them through package-internal fields, so the core reaches
// them through the narrow EnvPuller/FilesPuller/Applier seams instead
// (design 0075 §4.1's alias mechanism, adapted — see the extraction
// worklog for the divergence record).
package delivery

import "errors"

// EnvResponse is the /v1/spawn-env wire shape: the current secrets-env
// delta plus the sidecar's revision over it. The supervisor derives
// spawned_rev from the delta IT applied — never from this Rev field
// (terminal verification, design 0057 I4).
type EnvResponse struct {
	Env map[string]string `json:"env"`
	Rev string            `json:"rev"`
}

// FileEntry is one delivered file in the /v1/spawn-files wire shape:
// the absolute target (validated against the delivery roots by the
// supervisor's applier), the consumer-contract mode, and the canonical
// bytes.
type FileEntry struct {
	Path    string `json:"path"`
	Mode    int    `json:"mode"`
	Content []byte `json:"content"`
}

// FilesResponse carries the manifest plus the staging-side revision.
// The supervisor derives files_rev from the files IT applied — never
// from this Rev field (terminal verification, design 0057 I4, same
// doctrine as spawned_rev).
type FilesResponse struct {
	Files []FileEntry `json:"files"`
	Rev   string      `json:"rev"`
}

// StateReport is the terminal-verified spawn-env state (US-70.1,
// design 0057 I4/I10): the revision of the delta the last-spawned child
// actually spawned with, plus the machine-readable degrade reasons when
// delivery is not complete. Crosses the control socket as part of
// `status`; contains no env values (A.4 invariant 1). Degraded is the
// DISJUNCTION of the two families' latches.
type StateReport struct {
	SpawnedRev string
	Degraded   bool
	Reason     string
	// The file-class delivery state (R2b, #1165): the terminal revision
	// over the files actually written by this uid and its degrade reason
	// ("" healthy).
	FilesRev    string
	FilesReason string
}

// Machine-readable degrade reason codes (design 0057 I10/I13): plumbed
// supervisor → control socket → sidecar healthz → CRD status. A silent
// degrade is a review-failing defect. The string values are the wire
// contract — frozen (a mixed fleet decodes them).
const (
	ReasonEnvUnavailable  = "spawn_env_unavailable"
	ReasonEnvUnauthorized = "spawn_env_unauthorized"
	ReasonEnvNoCredential = "spawn_env_no_credential"
	ReasonEnvBadResponse  = "spawn_env_bad_response"
)

// The file-family reason codes (design 0057 I10), plumbed alongside the
// env family.
const (
	ReasonFilesUnavailable  = "spawn_files_unavailable"
	ReasonFilesUnauthorized = "spawn_files_unauthorized"
	ReasonFilesNoCredential = "spawn_files_no_credential"
	ReasonFilesBadResponse  = "spawn_files_bad_response"
	ReasonFilesBadPath      = "spawn_files_bad_path"
)

// ErrBadDeliveryPath marks a manifest entry outside the delivery roots
// or with a deliverable-weakening mode — the whole manifest is refused
// (a manifest the platform did not build would surface as
// spawn_files_bad_path). Shared identity with the harness appliers: the
// embedding harness's fileDelivery wraps this sentinel, so errors.Is
// classifies an apply refusal the same way on both sides of the seam.
var ErrBadDeliveryPath = errors.New("delivery path/mode outside contract")
