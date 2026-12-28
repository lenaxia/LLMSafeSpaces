// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// agent_config_delivery.go — the agentd wiring of the harness-agnostic
// agent-config apply discipline (pkg/agent/configdelivery; the
// 2026-12-13 orchestrator-incident, tsk-leisure-railroad-sings).
//
// Three seams meet here:
//
//   - the STORE: LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR (controller-set
//     on the pi sidecar: /sandbox-runtime/agent-config/pi) arms the
//     symlink-delivery farm — the writer's renders land in the
//     sidecar-owned target dir and the harness config paths in the
//     user-writable shared dir become links. Unset = the flat
//     coordinate (single-container topology, legacy inits, mixed-fleet
//     old-controller pods) with per-entry fail-soft and the escalation
//     as defense in depth.
//
//   - the ESCALATOR (layer 3): the uid-1000 side that can unlink
//     workspace-user files. Sidecar mode → the control-socket
//     agent_config_quarantine method (the supervise-* process); every
//     other topology (single-container agentd, the legacy
//     materialize/relay inits) → the same quarantine function run
//     in-process, because agentd IS the uid-1000 side there. At
//     sidecar boot the supervisor is not up yet: the escalation call
//     fails, the conflict is recorded, and the batch pipeline's
//     ensure-before-Apply retries it once the socket answers —
//     cooperation converging, never a crash-loop.
//
//   - the ENSURE (layer 1's boot half): every armed construction runs
//     the idempotent farm pass (agent.ConfigDeliveryEnsurer) and logs
//     every conflict loudly. Boot migration — a real file at a link
//     path from the flat layout — is quarantined + replaced here.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/pi"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// agentConfigTargetDirEnv is the store-arming knob: the sidecar-owned
// render-target dir. Set → the farm; unset → flat. The controller sets
// it ONLY on the pi sidecar (the one harness whose config dir is
// user-writable — /pi-agent, world-writable sticky tmpfs shared by
// both containers); the opencode leg's config dir is sidecar-RW /
// workspace-RO by mount, the same integrity without a farm.
const agentConfigTargetDirEnv = "LLMSAFESPACES_AGENT_CONFIG_TARGET_DIR"

// agentConfigTargetDirFromEnv resolves the target dir ("" = flat).
func agentConfigTargetDirFromEnv() string {
	return envOrDefault(agentConfigTargetDirEnv, "")
}

// agentConfigEscalator resolves the uid-1000 quarantine escalation for
// this process: sidecar mode → the control-socket method (the
// supervise-* process owns the rename); otherwise the in-process
// quarantine (this process IS the uid-1000 side — single-container
// agentd, the legacy materialize/relay init containers).
func agentConfigEscalator() agent.ForeignEntryQuarantiner {
	if agentdRunsAsSidecar {
		cc := newControlClient(ControlSocketAddr())
		return func(path string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return cc.QuarantineAgentConfig(ctx, path)
		}
	}
	return quarantineForeignFile
}

// newPiConfigWriter constructs the pi writer with the delivery store
// armed from the env and runs the farm ensure (idempotent): boot
// migration — a real file at a link path — is quarantined (via the
// escalation when foreign) and replaced, loudly. Construction order
// matters: NewConfigWriter's loadExisting READS the pre-migration
// files BEFORE the ensure quarantines them, so their captured state
// (a hand-written settings.json's non-platform keys) survives into
// the first render — quarantine moves the FILE, never the content's
// contribution to the render.
//
// The uid-split ownership rule (the 0.44.47 models incident):
// /pi-agent is the emptyDir default — world-writable + sticky — and
// the kernel's fs.protected_symlinks hardening denies EVERY uid but
// the dir's owner (root) and the LINK's owner from following a
// symlink there. The harness runs as uid 1000; a link created by the
// uid-2000 sidecar is permanently unreadable for it — no matter the
// target's group bits. So the LINKS ARE OWNED BY THE UID-1000
// SUPERVISOR:
//
//   - sidecar mode (uid 2000, agentdRunsAsSidecar): the store defers
//     link creation — it renders targets and quarantines residue,
//     never creates a link (and self-cleans its own pre-fix residue).
//   - supervisor mode (uid 1000): the store creates/owns the links.
//     The ensure runs BEFORE NewConfigWriter's loadExisting here (the
//     load then reads the farm's rendered targets through links this
//     uid owns — followable), so a supervisor boot can never seed
//     empty sources over a live config and wipe it with the boot
//     stamp.
func newPiConfigWriter(agentDir string, opts ...pi.ConfigWriterOption) *pi.ConfigWriter {
	esc := agentConfigEscalator()
	if target := agentConfigTargetDirFromEnv(); target != "" {
		store := configdelivery.NewStore(agentDir, target, esc)
		if agentdRunsAsSidecar {
			store.DeferLinkCreation()
		} else {
			// The link-owning side: establish the farm BEFORE the
			// writer's loadExisting (the comment above — the load reads
			// through followable links into the rendered targets).
			for _, c := range store.Ensure() {
				if log != nil {
					log.Warn("agent-config delivery: conflict (supervisor link pass)",
						zap.String("file", c.File),
						zap.String("path", c.Path),
						zap.String("reason", string(c.Reason)),
						zap.String("quarantinedTo", c.QuarantinedTo),
						zap.String("detail", c.Detail),
						zap.String("agentDir", agentDir),
					)
				}
			}
		}
		opts = append(opts, pi.WithConfigStore(store))
	}
	w := pi.NewConfigWriter(agentDir, opts...)
	ensureConfigDelivery(w, agentDir)
	return w
}

// newOpenCodeConfigWriter is the opencode twin. The production
// sidecar topology arms no store (agentd-config is sidecar-RW /
// workspace-RO — integrity by mount, the US-4b shape); the arming
// exists so the discipline is one mechanism for ANY harness (the
// class pins run both arms through it) and for a future shared-dir
// opencode topology.
func newOpenCodeConfigWriter(path string, opts ...opencode.ConfigWriterOption) *opencode.ConfigWriter {
	esc := agentConfigEscalator()
	if target := agentConfigTargetDirFromEnv(); target != "" {
		opts = append(opts, opencode.WithConfigStore(configdelivery.NewStore(filepath.Dir(path), target, esc)))
	}
	// #2585: every provider block this writer renders carries the
	// provider deadlines (first token, stall, request total).
	opts = append(opts, opencode.WithProviderDeadlines(providerDeadlinesFromEnv()))
	w := opencode.NewConfigWriter(path, opts...)
	ensureConfigDelivery(w, path)
	return w
}

// ensureConfigDelivery runs the (idempotent) farm pass off any armed
// writer and logs every conflict: the typed record is the loud
// surface — silence was the pre-fix behavior. Unarmed/flat writers
// report nothing (a no-op ensure).
func ensureConfigDelivery(writer agent.AgentConfigWriter, location string) {
	ensurer, ok := writer.(agent.ConfigDeliveryEnsurer)
	if !ok {
		return
	}
	for _, c := range ensurer.EnsureConfigDelivery() {
		if log != nil {
			log.Warn("agent-config delivery: conflict",
				zap.String("file", c.File),
				zap.String("path", c.Path),
				zap.String("reason", string(c.Reason)),
				zap.String("quarantinedTo", c.QuarantinedTo),
				zap.String("detail", c.Detail),
				zap.String("location", location),
			)
		}
	}
}

// conflictSummary renders the typed conflict set for a response body
// (the resync error message): one "file (reason[, quarantined to …])"
// clause per entry — machine-readable fields ride the structured
// conflicts array; this is the human-readable one-line form.
func conflictSummary(conflicts []agent.ConfigFileConflict) string {
	parts := make([]string, 0, len(conflicts))
	for _, c := range conflicts {
		clause := fmt.Sprintf("%s (%s", c.File, c.Reason)
		if c.QuarantinedTo != "" {
			clause += ", quarantined to " + c.QuarantinedTo
		}
		clause += ")"
		parts = append(parts, clause)
	}
	return strings.Join(parts, "; ")
}

// supervisorLinkConflicts holds the supervise-pi boot pass's config
// link conflicts (the foreign_link_unfollowable class — a link at a
// harness path the harness uid cannot follow; unresolvable in-process,
// the sticky dir forbids the non-owner's unlink). The supervisor's own
// healthz reads it via agentConfigConflictSnapshotFor; the SIDECAR
// topology mirrors it over the control socket's status seam (the
// legacyScrubSnapshot pattern — newPiControlSocketServer wires the
// snapshot, supervisorStatusStore caches the poll, and
// agentConfigConflictSnapshotFor merges BOTH sources so every
// topology's healthz + the CRD mirror carry the set).
var supervisorLinkConflicts atomic.Pointer[[]agentd.AgentConfigConflict]

// ensurePiSupervisorConfigLinks is the supervise-pi boot step (the
// 0.44.47 models incident's fix, #2348): the LINKS-ONLY, uid-1000
// link-owning pass over the farm. The sidecar's deferred store never
// created links (fs.protected_symlinks: a uid-2000 link in the
// world-writable sticky agent dir is permanently unfollowable by the
// uid-1000 harness); this pass creates them as the follower's own uid
// — BEFORE any pi child spawns. LINKS ONLY: no writer construction, no
// Apply, no target writes — the sidecar's startup-probe-gated render
// owns the targets (the sticky-bit /tmp discipline: the harness's pi
// lock machinery creates beside them, never swaps them).
func ensurePiSupervisorConfigLinks() []agentd.AgentConfigConflict {
	target := agentConfigTargetDirFromEnv()
	if target == "" {
		return nil // flat topology (legacy controller) — no farm, no links
	}
	conflicts := pi.EnsureSupervisorLinkFarm(configdelivery.NewStore(sidecarPiAgentDir(), target, agentConfigEscalator()))
	if len(conflicts) == 0 {
		return nil
	}
	out := make([]agentd.AgentConfigConflict, 0, len(conflicts))
	for _, c := range conflicts {
		if log != nil {
			log.Warn("agent-config delivery: conflict (supervisor link pass)",
				zap.String("file", c.File),
				zap.String("path", c.Path),
				zap.String("reason", string(c.Reason)),
				zap.String("quarantinedTo", c.QuarantinedTo),
				zap.String("detail", c.Detail),
			)
		}
		out = append(out, agentd.AgentConfigConflict{
			File:          c.File,
			Path:          c.Path,
			Reason:        string(c.Reason),
			QuarantinedTo: c.QuarantinedTo,
			Detail:        c.Detail,
		})
	}
	return out
}
