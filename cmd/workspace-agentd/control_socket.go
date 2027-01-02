// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// Control socket v1 — design 0051 Appendix A.
//
// supervised sidecar agentd ⇄ supervise-opencode (PID 1 of the workspace
// container), 127.0.0.1:4099. One JSON request per TCP connection, one
// JSON response back; no framing, sessions, or streaming. Deliberately
// unauthenticated per the capability-equivalence rule (A.4): every
// capability this socket grants is strictly weaker than what same-uid
// code already holds (SIGKILL/SIGSTOP/ptrace//proc). The two permanent
// invariants are enforced here, not just documented:
//
//	(1) no method returns env values — spawn_env is write-only;
//	(2) restart takes a closed reason enum, never argv — unknown params
//	    are rejected with bad_request rather than ignored (argv is not an
//	    "additive field", it is a capability).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// ControlSocketPort is the fixed v1 port (design 0051 A.0).
const ControlSocketPort = 4099

// controlProtocolVersion is the only supported wire version (A.1).
const controlProtocolVersion = 1

// restartReasons is the CLOSED enum (A.2 / A.4 invariant 2).
var restartReasons = map[string]bool{
	"health_watchdog":            true,
	RestartReasonRelayInjector:   true,
	RestartReasonPromptPathWedge: true,
	"session_aware":              true,
	"credential_reload":          true,
	"manual":                     true,
}

type controlRequest struct {
	V      *int           `json:"v"`
	ID     *int64         `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type controlResponse struct {
	V      int            `json:"v"`
	ID     int64          `json:"id"`
	Result map[string]any `json:"result,omitempty"`
	Error  *controlError  `json:"error,omitempty"`
}

type controlError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// supervisedProc abstracts the supervised child for the socket handlers
// (production: *managedProcess; tests: the fake in the _test file).
type supervisedProcIface interface {
	Restart(reason string, graceSeconds int) (restarted, inProgress bool)
	State() (pid int, state string, restarts int, lastRestartAt time.Time)
	SetSpawnEnv(env map[string]string)
	// SpawnEnvState reports the terminal-verified spawn-env delivery
	// state (US-70.1, design 0057 I4): the revision the last-spawned
	// child actually spawned with, plus any degrade reason. A revision
	// hash and a reason code only — no env values (A.4 invariant 1).
	SpawnEnvState() spawnEnvStateReport
	// RefreshFiles re-pulls the staged spawn-files manifest and applies
	// it without touching the child — the live-reload path for file-class
	// secret changes (ssh-key, git-credential, secret-file). Files land
	// on disk uid-owned; the editor reads them at invocation time, so no
	// restart is warranted.
	RefreshFiles() (filesRev string, filesReason string)
}

// vitalsProvider is the OPTIONAL capability behind the `vitals` method
// (#1632 fix #1 — sidecar CPU evidence): the supervisor reads
// /proc/<child>/stat and its cgroup cpu.stat in ITS pidns/cgroupns
// (kernel-level reads — they work even when the child's event loop is
// wedged) and reports the counters; the sidecar samples twice across its
// window to derive a CPU delta. Capability-typed (not on the main iface)
// so older test fakes and any non-supervising implementer keep compiling
// and answer method_unknown, which the client degrades to
// evidence-unavailable — the exact mixed-fleet semantics of an older
// supervisor binary that predates the method.
type vitalsProvider interface {
	// ChildVitals reports the supervised child's pid, utime+stime
	// (clock ticks), and cgroup throttled_usec at one instant.
	ChildVitals() (pid int, cpuTicks float64, throttledUS float64, err error)
}

// crashRestartReport is the #1776 crash-attribution slice of the
// status method: the supervisor's LIFETIME count of crash-classified
// respawns (since supervisor boot — NOT managedProcess's resetting
// backoff counter) plus the latest crash's classification. Read-only
// on the wire; no env values, no argv (A.4 invariants hold).
type crashRestartReport struct {
	CrashRestarts   int
	LastCrashReason string
	LastCrashAt     time.Time
}

// crashReporter is the OPTIONAL capability behind the status method's
// crash-attribution fields (#1776): the supervisor (supervise-opencode)
// classifies unexpected child exits at the managedProcess crash decision
// point — the same decision point and strings (crash/oom) as the
// restart-reason marker — and surfaces the lifetime count so the
// sidecar's status poller can attribute crash respawns into the
// agent-restart log. Capability-typed (vitalsProvider precedent) so
// older test fakes keep compiling, and a pre-#1776 supervisor binary
// simply omits the fields — the sidecar's mixed-fleet decode reads
// absence as no evidence, never a miscount.
type crashReporter interface {
	CrashRestartReport() crashRestartReport
}

// supervisorNamer is the OPTIONAL capability behind hello's
// self-identification: the supervised proc names the supervisor arm
// that serves the socket ("supervise-opencode" / "supervise-pi") —
// #2261's review round, the style finding: hello hardcoded the
// opencode name, so a pi pod's control socket introduced itself as
// the opencode supervisor, the exact one-harness lie the parity gate
// exists to make unlandable. Capability-typed (vitalsProvider/
// crashReporter precedent) so older test fakes keep compiling and
// keep the pre-capability wire answer — the mixed-fleet semantics of
// an older supervisor binary; every PRODUCTION proc implements it,
// and the parity gate holds hello to each arm's own name.
// foreignEntryQuarantiner is the OPTIONAL capability behind the
// `agent_config_quarantine` method (the 2026-12-13 incident's
// cross-uid escalation): the uid-1000 supervisor side renames a
// foreign-owned file blocking one of the AgentConfigWriter's config
// paths into the harness dir's .agentd-quarantine/ subtree and
// returns the destination. The writer side (uid 2000, the sidecar)
// is POSIX-denied exactly that rename under the shared dir's sticky
// bit — the two uids cooperate through this method instead of
// deadlocking. Capability-typed (vitalsProvider precedent) so older
// test fakes keep compiling and answer method_unknown — the
// mixed-fleet semantics of a supervisor binary that predates the
// method: the writer records the conflict, surfaces it, and retries
// on the next pass.
type foreignEntryQuarantiner interface {
	QuarantineForeignFile(path string) (quarantinedTo string, err error)
}

type supervisorNamer interface {
	// SupervisorName is the serving supervisor's subcommand name
	// (hello's "supervisor" field).
	SupervisorName() string
}

type controlSocketServer struct {
	ln   net.Listener
	proc supervisedProcIface

	// metricsSource, when non-nil, supplies the `metrics` method's
	// cgroup numbers (US-2: the supervisor's own cgroup = the workspace
	// container's). Nil keeps the US-1 reserved envelope.
	metricsSource func() *cgroupMetrics

	// linkConflictsSnapshot, when non-nil, supplies the `status`
	// method's config_link_conflicts slice (#2348): the supervise-pi
	// boot link pass's typed conflicts (the foreign_link_unfollowable
	// class) ride the same seam the legacy-scrub report rides — the
	// uid-1000 supervisor holds the only copy, the sidecar's healthz
	// mirror polls it here.
	linkConflictsSnapshot func() []agentd.AgentConfigConflict
	// legacyScrubSnapshot, when non-nil, supplies the `status` method's
	// legacy-scrub report (US-72.6: the uid-1000 supervisor RUNS the
	// boot scrub in sidecar mode — it is the only process that can see
	// /workspace — and the sidecar's healthz mirror reads it through
	// THIS status method; run 36135708380 found the #1537 wiring
	// single-container-only).
	legacyScrubSnapshot func() *agentd.LegacyScrubHealth

	mu     sync.Mutex
	closed bool

	// restartMu serializes restart execution (A.3): one at a time,
	// TryLock for the in_progress report.
	restartMu sync.Mutex

	// uploadApply is the design-0060 §3.2 method engine — wired by the
	// supervisor's server construction; nil answers internal (a wiring
	// bug, never a silent no-op).
	uploadApply *uploadApplyEngine

	// diskRecover (+#1601) runs the mechanical disk-recovery engine in
	// the supervisor (the only agentd process with the RW PVC view in
	// sidecar mode). Nil answers internal — never a silent no-op.
	diskRecover diskRecoverEngine

	// scriptExec (#1878) executes workflow/trigger script nodes in the
	// WORKSPACE container (the session environment): the sidecar's
	// execScriptNode forwards handlers here because its own FROM-scratch
	// container has no /tmp, no interpreters, and a read-only
	// /workspace. Nil answers internal — never a silent no-op.
	scriptExec *scriptExecEngine

	// fsAudit (+#1808) runs the zero-fill corruption scan in the
	// supervisor (same RW-PVC-view finding as diskRecover). Nil answers
	// internal — never a silent no-op.
	fsAudit fsAuditEngine
	// ocStorage (tsk-rainy-gondola-exhales) runs the opencode data-dir
	// report/GC in the uid-1000 supervisor (the RW view of the 0600
	// db and snapshot repos). Nil answers internal — never a silent
	// no-op.
	ocStorage opencodeStorageEngine
	// harnessStatus (S5, capability-typed like vitals): the non-opencode
	// harness driver's parity snapshot — supervise-pi's state aggregator
	// over the JSONL-RPC children. Served to the sidecar's poller
	// (harness_driver.go); absent on supervise-opencode (its statusz
	// derivation is the inline HTTP+SSE path).
	harnessStatus harnessStatusSource

	// bootID is this supervisor process's per-boot identity (#2596),
	// served as the status method's supervisor_boot_id. Empty omits it
	// (bare test constructions; the wire shape of an older supervisor).
	bootID string
}

// supervisorBootID identifies THIS supervisor process for its whole
// life (#2596). The supervisor dies with the workspace container (an
// OOM kill under kubelet's memory.oom.group takes the whole container),
// and the new supervisor's restart epoch starts at 0 again while its
// deterministic early spawn can reproduce the old child PID: the
// (child PID, epoch) pair the sidecar used to detect generation
// boundaries could not see that restart. A fresh random id per process
// start can. Random, not a clock: two boots inside one clock tick must
// still differ.
var supervisorBootID = newSupervisorBootID()

func newSupervisorBootID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on Linux; the clock fallback keeps
		// the id non-empty (still distinct across container restarts).
		return fmt.Sprintf("t%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

func newControlSocketServer(addr string, proc supervisedProcIface) (*controlSocketServer, error) {
	var listenCfg net.ListenConfig
	ln, err := listenCfg.Listen(context.Background(), "tcp", addr) //nolint:noctx // loopback control socket; listener has no request ctx to inherit
	if err != nil {
		return nil, fmt.Errorf("control socket listen %s: %w", addr, err)
	}
	return &controlSocketServer{ln: ln, proc: proc, bootID: supervisorBootID}, nil
}

// addr returns the concrete listener address (":0" resolves).
func (s *controlSocketServer) addr() string { return s.ln.Addr().String() }

func (s *controlSocketServer) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.ln.Close()
}

// serve accepts until close(); each connection is handled on its own
// goroutine. A.3 originally specified single-threaded handling, but that
// lets one slow restart (seconds of child teardown) head-of-line-block
// every status/hello poll — contradicting the idempotency requirement
// the same section makes. Concurrency boundary: reads (hello/status/
// metrics) are lock-free; restart is serialized by restartMu;
// spawn_env stores atomically. The A.3 amendment lands with this code.
//
// #1644: a listener closed by ANY path (not just close() — the only
// path that sets the `closed` flag) makes Accept return net.ErrClosed
// permanently. That is terminal: retrying spins the loop forever with
// a WARN per iteration (~1M-line logs, dead CI jobs, zero test
// failures). ErrClosed therefore exits after one debug line; every
// OTHER error stays on the warn+retry path — transient failures
// (EMFILE-class) can self-heal, and killing the loop on them would
// break recovery.
func (s *controlSocketServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				slog.Debug("control socket accept loop stopped: listener closed", "err", err.Error())
				return
			}
			s.mu.Lock()
			stopped := s.closed
			s.mu.Unlock()
			if stopped {
				return
			}
			slog.Warn("control socket accept error", "err", err.Error())
			continue
		}
		go s.handleConn(conn)
	}
}

func (s *controlSocketServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	// The connection's lifetime bounds every method's ctx (§6.3: apply
	// holds must be cancellable); long-held methods bound themselves
	// (upload_apply wraps Apply in its own timeout and gives the ack a
	// fresh deadline arm — the blanket 10s stays for everything else).
	connCtx, connCancel := context.WithCancel(context.Background())
	defer connCancel()

	var req controlRequest
	dec := json.NewDecoder(conn)
	if err := dec.Decode(&req); err != nil {
		writeJSON(conn, controlResponse{V: controlProtocolVersion, ID: 0,
			Error: &controlError{Code: "bad_request", Message: "malformed JSON"}})
		return
	}

	if req.V == nil {
		writeJSON(conn, s.errResp(req.ID, "bad_request", "missing v"))
		return
	}
	if *req.V != controlProtocolVersion {
		writeJSON(conn, controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
			Error: &controlError{Code: "version_unsupported",
				Message: fmt.Sprintf("protocol version %d not supported (want %d)", *req.V, controlProtocolVersion)}})
		return
	}
	if req.ID == nil {
		writeJSON(conn, s.errResp(req.ID, "bad_request", "missing id"))
		return
	}
	if req.Method == "" {
		writeJSON(conn, s.errResp(req.ID, "bad_request", "missing method"))
		return
	}

	// NOTE: unknown top-level FIELDS are already tolerated (json.Decoder
	// ignores them — A.1 forward compat). Method dispatch is closed:
	switch req.Method {
	case "hello":
		writeJSON(conn, s.hello(req.ID))
	case "status":
		writeJSON(conn, s.status(req.ID))
	case "restart":
		writeJSON(conn, s.restart(req))
	case "spawn_env":
		writeJSON(conn, s.spawnEnv(req))
	case "refresh_files":
		writeJSON(conn, s.refreshFiles(req))
	case "metrics":
		writeJSON(conn, s.metrics(req.ID))
	case "vitals":
		writeJSON(conn, s.vitals(req.ID))
	case "upload_apply":
		writeJSON(conn, s.uploadApplyControlMethod(connCtx, conn, req))
	case "disk_recover":
		writeJSON(conn, s.diskRecoverControlMethod(connCtx, conn, req))
	case "script_exec":
		writeJSON(conn, s.scriptExecControlMethod(connCtx, conn, req, req.Params))
	case "fs_audit":
		writeJSON(conn, s.fsAuditControlMethod(connCtx, conn, req))
	case "storage_report":
		writeJSON(conn, s.storageReportControlMethod(connCtx, conn, req))
	case "storage_gc":
		writeJSON(conn, s.storageGCControlMethod(connCtx, conn, req))
	case "harness_status":
		writeJSON(conn, s.harnessStatusMethod(req.ID))
	case "agent_config_quarantine":
		writeJSON(conn, s.agentConfigQuarantineMethod(req))
	default:
		writeJSON(conn, s.errResp(req.ID, "method_unknown",
			fmt.Sprintf("method %q is not part of control protocol v1", req.Method)))
	}
}

func (s *controlSocketServer) hello(id *int64) controlResponse {
	pid, state, _, _ := s.proc.State()
	// #2261 review: the name comes from the proc's capability when
	// the arm implements it (both production arms do); the fallback is
	// the pre-capability wire contract, so a non-implementing stub or
	// an older supervisor binary decodes exactly as it always did.
	name := "supervise-opencode"
	if n, ok := s.proc.(supervisorNamer); ok {
		name = n.SupervisorName()
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(id),
		Result: map[string]any{
			"supervisor":  name,
			"pid":         pid,
			"child_state": state,
		}}
}

func (s *controlSocketServer) status(id *int64) controlResponse {
	pid, state, restarts, last := s.proc.State()
	var lastStr string
	if !last.IsZero() {
		lastStr = last.UTC().Format(time.RFC3339)
	}
	spawn := s.proc.SpawnEnvState()
	result := map[string]any{
		"child_pid":          pid,
		"child_state":        state,
		"restarts":           restarts,
		"last_restart_at":    lastStr,
		"spawned_rev":        spawn.SpawnedRev,
		"spawn_env_degraded": spawn.Degraded,
		"spawn_env_reason":   spawn.Reason,
		"files_rev":          spawn.FilesRev,
		"spawn_files_reason": spawn.FilesReason,
	}
	// #2596: additive (A.1) — an older sidecar ignores it, an older
	// supervisor omits it and the sidecar falls back to (pid, epoch).
	if s.bootID != "" {
		result["supervisor_boot_id"] = s.bootID
	}
	// #1776: crash-attribution fields ride the same additive-JSON
	// forward-compat rule as every status field (A.1): present when the
	// supervisor implements the capability, absent for a pre-#1776
	// binary. The attribution detail is emitted only when a crash was
	// actually classified (no evidence is not a crash).
	if cr, ok := s.proc.(crashReporter); ok {
		rep := cr.CrashRestartReport()
		result["crash_restarts"] = rep.CrashRestarts
		if rep.CrashRestarts > 0 {
			result["last_crash_reason"] = rep.LastCrashReason
			if !rep.LastCrashAt.IsZero() {
				result["last_crash_at"] = rep.LastCrashAt.UTC().Format(time.RFC3339)
			}
		}
	}
	if s.linkConflictsSnapshot != nil {
		if conflicts := s.linkConflictsSnapshot(); len(conflicts) > 0 {
			result["config_link_conflicts"] = conflicts
		}
	}
	if s.legacyScrubSnapshot != nil {
		if rep := s.legacyScrubSnapshot(); rep != nil {
			result["legacy_scrub"] = rep
		}
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(id), Result: result}
}

func (s *controlSocketServer) restart(req controlRequest) controlResponse {
	// A.4 invariant 2: closed reason enum; argv or any capability-shaped
	// param is a REJECTION, not an ignored unknown field.
	if _, hasArgv := req.Params["argv"]; hasArgv {
		return s.errResp(req.ID, "bad_request", "restart does not accept argv")
	}
	reason, _ := req.Params["reason"].(string)
	if !restartReasons[reason] {
		return s.errResp(req.ID, "bad_request",
			fmt.Sprintf("reason %q is not a known restart reason", reason))
	}
	grace := 30
	if g, ok := req.Params["grace_seconds"].(float64); ok && g > 0 && g <= 300 {
		grace = int(g)
	}
	// A.3 idempotency at the server: exactly one Restart runs at a time
	// (restartMu); a request arriving while one is in flight reports
	// in_progress instead of queueing (first restart's params win).
	if !s.restartMu.TryLock() {
		return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
			Result: map[string]any{"restarted": false, "in_progress": true}}
	}
	defer s.restartMu.Unlock()

	restarted, _ := s.proc.Restart(reason, grace)
	return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
		Result: map[string]any{"restarted": restarted, "in_progress": false}}
}

func (s *controlSocketServer) spawnEnv(req controlRequest) controlResponse {
	envRaw, ok := req.Params["env"].(map[string]any)
	if !ok {
		return s.errResp(req.ID, "bad_request", "spawn_env requires env object")
	}
	env := make(map[string]string, len(envRaw))
	for k, v := range envRaw {
		val, ok := v.(string)
		if !ok {
			return s.errResp(req.ID, "bad_request", "env values must be strings")
		}
		env[k] = val
	}
	s.proc.SetSpawnEnv(env)
	return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
		Result: map[string]any{"stored": true}}
}

// refreshFiles is the control-protocol v1 `refresh_files` method: re-pull
// the staged spawn-files manifest and apply it. The sidecar calls this
// after a batch containing file-class secrets materialized (found via
// #1244: file pulls previously ran only inside preSpawn, so file binds on
// a running workspace staged forever and ~/.ssh stayed empty).
func (s *controlSocketServer) refreshFiles(req controlRequest) controlResponse {
	filesRev, filesReason := s.proc.RefreshFiles()
	return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
		Result: map[string]any{
			"applied":     filesRev != "",
			"files_rev":   filesRev,
			"files_state": filesReason,
		}}
}

func (s *controlSocketServer) metrics(id *int64) controlResponse {
	// Field set frozen by A.2 (US-2): memory current/max, cpu usage and
	// throttled — sourced from the WORKSPACE container's cgroup, which
	// only the supervisor can read (0050 finding: the sidecar's own
	// cgroup is the wrong one). No source wired → reserved envelope.
	if s.metricsSource == nil {
		return controlResponse{V: controlProtocolVersion, ID: idOr(id),
			Result: map[string]any{"cgroup": map[string]any{}}}
	}
	m := s.metricsSource()
	if m == nil {
		m = &cgroupMetrics{}
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(id),
		Result: map[string]any{"cgroup": map[string]any{
			"memory_current_bytes": m.MemoryCurrentBytes,
			"memory_max_bytes":     m.MemoryMaxBytes,
			"cpu_usage_usec":       m.CPUUsageUsec,
			"cpu_throttled_usec":   m.CPUThrottledUsec,
			// Additive (A.5): the reclaim credit for the sidecar's board
			// spawn guard (2026-12-28 sidecar cgroup fix).
			"memory_reclaimable_file_bytes": m.MemoryReclaimableFileBytes,
		}}}
}

// vitals is the `vitals` method (#1632 fix #1): one instant snapshot of
// the supervised child's pid, utime+stime ticks, and cgroup throttled
// usec, read in the supervisor's own pidns/cgroupns. The sidecar's
// watchdog samples it twice across its window to make cpuKnown=true
// reachable in sidecar mode. A proc that does not implement the
// vitalsProvider capability answers method_unknown — identical to an
// older supervisor binary, so the client-side degradation path is one
// code path for both mixed-fleet halves.
func (s *controlSocketServer) vitals(id *int64) controlResponse {
	vp, ok := s.proc.(vitalsProvider)
	if !ok {
		return s.errResp(id, "method_unknown",
			"method \"vitals\" is not part of control protocol v1")
	}
	pid, ticks, throttledUS, err := vp.ChildVitals()
	if err != nil {
		return s.errResp(id, "vitals_unavailable", err.Error())
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(id),
		Result: map[string]any{
			"child_pid":           pid,
			"cpu_ticks":           ticks,
			"cgroup_throttled_us": throttledUS,
		}}
}

func (s *controlSocketServer) errResp(id *int64, code, msg string) controlResponse {
	return controlResponse{V: controlProtocolVersion, ID: idOr(id),
		Error: &controlError{Code: code, Message: msg}}
}

func idOr(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

func writeJSON(conn net.Conn, resp controlResponse) {
	_ = json.NewEncoder(conn).Encode(resp)
}

// harnessStatusMethod serves `harness_status`: the harness driver's
// parity snapshot (sessions, busy ages, last progress, version) as the
// result map. Capability-typed: a server without the field answers
// method_unknown, which the sidecar's poller degrades to
// evidence-unavailable — the mixed-fleet semantics of an older
// supervisor binary.
func (s *controlSocketServer) harnessStatusMethod(id *int64) controlResponse {
	if s.harnessStatus == nil {
		return s.errResp(id, "method_unknown",
			"this supervisor serves no harness_status capability (opencode-shaped supervisor)")
	}
	snap := s.harnessStatus.HarnessStatus()
	raw, err := json.Marshal(snap)
	if err != nil {
		return s.errResp(id, "internal", err.Error())
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return s.errResp(id, "internal", err.Error())
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(id), Result: result}
}

// agentConfigQuarantineMethod is the control-protocol v1
// `agent_config_quarantine` method: the cross-uid escalation leg.
// Params: {"path": "<absolute path of the foreign entry>"}. The
// supervisor (uid 1000 — the side POSIX allows to unlink/rename
// workspace-user files in the shared sticky dir) moves the entry to
// the harness dir's .agentd-quarantine/ subtree and answers with
// {"quarantinedTo": "<destination>"}; the sidecar's writer retries
// the blocked entry and the platform-owned file lands. The quarantined
// file is PRESERVED (ownership and mode untouched by the rename) and
// the conflict record surfaces both the original path and the
// destination to the user.
func (s *controlSocketServer) agentConfigQuarantineMethod(req controlRequest) controlResponse {
	capable, ok := s.proc.(foreignEntryQuarantiner)
	if !ok {
		return s.errResp(req.ID, "method_unknown",
			"this supervisor serves no agent_config_quarantine capability")
	}
	pathRaw, ok := req.Params["path"]
	if !ok {
		return s.errResp(req.ID, "bad_request", "missing path")
	}
	path, ok := pathRaw.(string)
	if !ok || path == "" {
		return s.errResp(req.ID, "bad_request", "path must be a non-empty string")
	}
	dest, err := capable.QuarantineForeignFile(path)
	if err != nil {
		return s.errResp(req.ID, "quarantine_failed", err.Error())
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID),
		Result: map[string]any{"quarantinedTo": dest}}
}
