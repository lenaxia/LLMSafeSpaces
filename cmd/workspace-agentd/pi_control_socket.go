// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_control_socket.go — #2261: supervise-pi's control-socket
// construction, the pi arm of the harness parity contract.
//
// The control socket's engine-backed methods (upload_apply,
// disk_recover, script_exec, fs_audit) and its sourced methods
// (metrics, status's legacy-scrub report) are HARNESS-NEUTRAL
// supervisor duties: they exist because the supervisor is the uid-1000
// PID 1 of the WORKSPACE container — the only standing process with
// the RW /workspace view, the shared tmpfs staging path, the
// interpreters, and the workspace cgroup. That is true of supervise-pi
// exactly as it is of supervise-opencode; nothing about the pi process
// model (JSONL-RPC children on stdio) changes one of those facts.
//
// Before #2261 only supervise-opencode wired the engines
// (newSupervisorControlServer); the pi entry built the bare server and
// set harnessStatus, so every engine-backed method answered the
// "engine unwired" internal error on pi pods — the fourth instance of
// the one-harness wiring class (#2226 file secrets, #2245 env
// credentials, #2258 caller identity, #2261 file upload). The gate
// (control_socket_parity_gate_test.go) makes the whole class
// structurally unlandable: every dispatched method must be answered by
// EVERY harness construction.
//
// The ONE deliberate asymmetry stays capability-typed and ledgered in
// the gate: harness_status (pi's aggregator snapshot — opencode's
// statusz derives from its inline HTTP+SSE path, so it answers
// method_unknown there by design, the mixed-fleet semantics).

import (
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// newPiControlSocketServer builds supervise-pi's control socket with
// the full harness-neutral engine set — the exact mirror of the
// opencode arm's newSupervisorControlServer, extracted so the wiring
// is pinnable by test (the parity gate's pi arm) instead of living
// inline in the never-returning runSupervisePiCommand. uploadEngine is
// the boot-constructed instance the entry shares with the destination
// sweeper (the supervise_opencode.go:98 construction, one engine per
// process).
func newPiControlSocketServer(addr string, sup *piSupervisor, uploadEngine *uploadApplyEngine) (*controlSocketServer, error) {
	srv, err := newControlSocketServer(addr, &piSupervisorProc{sup: sup})
	if err != nil {
		return nil, err
	}
	// US-2: the supervisor's own cgroup IS the workspace container's
	// (the 0050 finding) — supervise-pi is PID 1 of the same container,
	// so the sidecar's statusz/pressure surfaces read the same numbers
	// through this socket on a pi pod.
	srv.metricsSource = newWorkspaceCgroupReader().read
	// #2261 (design 0060 §3.2): the upload_apply engine — harness-
	// neutral by construction (env for the staging dir and destination
	// path). Nil answers internal ("upload_apply engine unwired") —
	// the exact error the issue was filed on.
	srv.uploadApply = uploadEngine
	// #1601: the supervisor (uid 1000, RW PVC view) is the
	// disk-recovery executor in sidecar mode — the sidecar forwards
	// disk_recover over this socket on pi pods exactly as on opencode
	// pods (sidecar_mode.go wires the forwarder unconditionally). A
	// bad compiled-in manifest fails the supervisor boot (fail-loud
	// doctrine), mirroring the opencode arm.
	diskRecover, derr := newDiskRecoverEngine()
	if derr != nil {
		_ = srv.close()
		return nil, derr
	}
	srv.diskRecover = diskRecover
	// #1878: script nodes execute in the WORKSPACE container — the
	// sidecar's script dispatches land here on pi pods too (the
	// workflow mux is harness-neutral) and run with the pi sessions'
	// env construction (the shared piChildParentEnv parent block + the
	// live spawn delta), so interpreters, the tools on PATH, and the
	// secrets-env resolve exactly as they do for pi session children.
	srv.scriptExec = newScriptExecEngine(func() []string {
		return parentPlusDelta(piChildParentEnv(sup.cfg.AgentDir), sup.coreOrInit().SnapshotDelta())
	})
	// #1808: the zero-fill corruption scan over the same RW PVC view.
	srv.fsAudit = newFsAuditEngine()
	// tsk-rainy-gondola-exhales parity: pi pods have no opencode data
	// dir, so the engine reports present:false and frees nothing — but
	// the method is answered (the #2261 parity gate).
	srv.ocStorage = localOpencodeStorage()
	// #2348: the boot link pass's typed conflicts ride the status
	// method to the sidecar's healthz mirror (the same seam pattern
	// as the scrub report below): the supervisor's store is local to
	// its boot step, so the global is the transport.
	srv.linkConflictsSnapshot = func() []agentd.AgentConfigConflict {
		if cs := supervisorLinkConflicts.Load(); cs != nil {
			return *cs
		}
		return nil
	}
	// US-72.6: the one-time legacy-key scrub report rides the status
	// method to the sidecar's healthz mirror — the same boot wiring
	// the entry performs (supervise-opencode's two lines verbatim).
	srv.legacyScrubSnapshot = func() *agentd.LegacyScrubHealth {
		if tr := supervisorLegacyScrub.Load(); tr != nil {
			return tr.snapshot()
		}
		return nil
	}
	// S5: pi's harness-status capability — the aggregator snapshot
	// over the JSONL-RPC children (the one deliberate asymmetry; see
	// the file comment and the parity gate's ledger).
	srv.harnessStatus = sup
	return srv, nil
}
