// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// control_client.go — US-2 (design 0051 Appendix A): the sidecar's
// control-socket client. One TCP connection per request, one JSON object
// each way (A.1) — no pooling, no sessions: the protocol is deliberately
// minimal and the client mirrors it.
//
// Failure posture: transport errors (supervisor restarting, socket gone)
// are ordinary Go errors; protocol errors come back as *controlError with
// the wire code. Callers must treat every failure as "no evidence /
// no action" — never a panic, never a retry loop (A.3 volumes are 5s+).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/diskrecovery"
)

// ControlSocketAddr is the fixed v1 supervisor address (A.0).
func ControlSocketAddr() string { return fmt.Sprintf("127.0.0.1:%d", ControlSocketPort) }

// controlClientError wraps the wire controlError (A.3 closed code set)
// with a client-side Error() prefix; the Code field stays inspectable
// for callers routing on version_unsupported vs bad_request.
type controlClientError struct {
	ctl controlError
}

func (e *controlClientError) Error() string {
	return fmt.Sprintf("control socket: %s: %s", e.ctl.Code, e.ctl.Message)
}

func (e *controlClientError) Code() string { return e.ctl.Code }

// typed results — mirrors of the A.2 result objects.

type controlHello struct {
	Supervisor string `json:"supervisor"`
	PID        int    `json:"pid"`
	ChildState string `json:"child_state"`
}

type controlStatus struct {
	ChildPID      int       `json:"child_pid"`
	ChildState    string    `json:"child_state"`
	Restarts      int       `json:"restarts"`
	LastRestartAt time.Time `json:"-"`
	// US-70.1 terminal-verified spawn-env state (design 0057 I4/I10):
	// what the last-spawned child actually spawned with, plus the
	// delivery degrade reason when incomplete.
	SpawnedRev       string `json:"-"`
	SpawnEnvDegraded bool   `json:"-"`
	SpawnEnvReason   string `json:"-"`
	// R2b (#1165): the file-class delivery state — terminal rev over the
	// files the uid-1000 supervisor wrote, plus its degrade reason.
	FilesRev         string `json:"-"`
	SpawnFilesReason string `json:"-"`
	// US-72.6: the supervisor's boot-scrub report (sidecar mode — the
	// uid-1000 supervisor runs the scrub; the sidecar's healthz mirror
	// reads it from this status field). Nil until the boot scrub fires.
	LegacyScrub *agentd.LegacyScrubHealth `json:"-"`
	// #2348: the supervisor's boot config-link pass's typed conflicts
	// (the foreign_link_unfollowable class — links at harness paths the
	// harness uid cannot follow; unresolvable in-process, surfaced by
	// the sidecar's healthz mirror into the SAME configConflicts field
	// the CRD mirror reads). Nil/empty = no evidence (never silence
	// when the set is non-empty).
	ConfigLinkConflicts []agentd.AgentConfigConflict `json:"-"`
	// #1776: the supervisor's LIFETIME crash-respawn attribution. A
	// pre-#1776 supervisor omits the wire fields — zero values, which
	// the poller reads as no evidence (never a miscount).
	CrashRestarts   int       `json:"-"`
	LastCrashReason string    `json:"-"`
	LastCrashAt     time.Time `json:"-"`
	// SupervisorBootID is the supervisor process's per-boot identity
	// (#2596): it changes when the workspace container restarts. Empty
	// from a supervisor that predates it.
	SupervisorBootID string `json:"-"`
}

type controlRestartResult struct {
	Restarted  bool `json:"restarted"`
	InProgress bool `json:"in_progress"`
}

// controlClient speaks protocol v1 to the supervisor.
type controlClient struct {
	addr    string
	timeout time.Duration
	version int

	nextIDAtomic atomic.Int64
}

func newControlClient(addr string) *controlClient {
	return &controlClient{addr: addr, timeout: 2 * time.Second, version: controlProtocolVersion}
}

func (c *controlClient) nextID() int64 { return c.nextIDAtomic.Add(1) }

// call performs one request/response round trip.
func (c *controlClient) call(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	res, err, _ := c.callDeadline(ctx, method, params, c.timeout)
	return res, err
}

// callDeadline is call with an explicit per-invocation deadline. The
// third return reports whether the armed deadline is what failed (a
// net timeout on the deadline THIS call set — os.ErrDeadlineExceeded on
// the round trip) — the deterministic signal UploadApply's §3.3
// timeout classification rests on: no clock race between the conn arm
// and the ctx timer, because the two are the same arm when derived.
func (c *controlClient) callDeadline(ctx context.Context, method string, params map[string]any, timeout time.Duration) (map[string]any, error, bool) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return nil, fmt.Errorf("control socket: dial %s: %w", c.addr, err), false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	res, err := c.roundTrip(conn, method, params)
	deadlineFired := err != nil && errors.Is(err, os.ErrDeadlineExceeded)
	return res, err, deadlineFired
}

// roundTrip is the encode/decode half of a call (post-dial,
// post-deadline), split out so callDeadline can classify the failure.
func (c *controlClient) roundTrip(conn net.Conn, method string, params map[string]any) (map[string]any, error) {

	id := c.nextID()
	req := struct {
		V      int            `json:"v"`
		ID     int64          `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params,omitempty"`
	}{V: c.version, ID: id, Method: method, Params: params}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, fmt.Errorf("control socket: write %s: %w", method, err)
	}

	var resp struct {
		V      int            `json:"v"`
		ID     int64          `json:"id"`
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return nil, fmt.Errorf("control socket: read %s: %w", method, err)
	}
	if resp.Error != nil {
		return nil, &controlClientError{ctl: controlError{Code: resp.Error.Code, Message: resp.Error.Message}}
	}
	return resp.Result, nil
}

func (c *controlClient) Hello(ctx context.Context) (*controlHello, error) {
	res, err := c.call(ctx, "hello", map[string]any{})
	if err != nil {
		return nil, err
	}
	h := &controlHello{}
	_ = json.Unmarshal(mustMarshal(res), h)
	return h, nil
}

func (c *controlClient) Status(ctx context.Context) (*controlStatus, error) {
	res, err := c.call(ctx, "status", map[string]any{})
	if err != nil {
		return nil, err
	}
	return decodeControlStatus(res)
}

// decodeControlStatus decodes the status method's result payload (the
// wire tags live HERE — extracted from Status so the legacy_scrub tag
// agreement is pinnable without a socket round-trip, US-72.6 r1: a
// locally-declared test struct cannot catch a typo in this table).
func decodeControlStatus(res map[string]any) (*controlStatus, error) {
	raw := struct {
		ChildPID            int                          `json:"child_pid"`
		ChildState          string                       `json:"child_state"`
		Restarts            int                          `json:"restarts"`
		LastRestartAt       string                       `json:"last_restart_at"`
		SpawnedRev          string                       `json:"spawned_rev"`
		SpawnEnvDegraded    bool                         `json:"spawn_env_degraded"`
		SpawnEnvReason      string                       `json:"spawn_env_reason"`
		FilesRev            string                       `json:"files_rev"`
		SpawnFilesReason    string                       `json:"spawn_files_reason"`
		LegacyScrub         *agentd.LegacyScrubHealth    `json:"legacy_scrub"`
		ConfigLinkConflicts []agentd.AgentConfigConflict `json:"config_link_conflicts"`
		CrashRestarts       int                          `json:"crash_restarts"`
		LastCrashReason     string                       `json:"last_crash_reason"`
		LastCrashAt         string                       `json:"last_crash_at"`
		SupervisorBootID    string                       `json:"supervisor_boot_id"`
	}{}
	if err := json.Unmarshal(mustMarshal(res), &raw); err != nil {
		return nil, fmt.Errorf("control socket: status decode: %w", err)
	}
	st := &controlStatus{
		ChildPID:            raw.ChildPID,
		ChildState:          raw.ChildState,
		Restarts:            raw.Restarts,
		SpawnedRev:          raw.SpawnedRev,
		SpawnEnvDegraded:    raw.SpawnEnvDegraded,
		SpawnEnvReason:      raw.SpawnEnvReason,
		FilesRev:            raw.FilesRev,
		SpawnFilesReason:    raw.SpawnFilesReason,
		LegacyScrub:         raw.LegacyScrub,
		ConfigLinkConflicts: raw.ConfigLinkConflicts,
		CrashRestarts:       raw.CrashRestarts,
		LastCrashReason:     raw.LastCrashReason,
		SupervisorBootID:    raw.SupervisorBootID,
	}
	if raw.LastRestartAt != "" {
		t, err := time.Parse(time.RFC3339, raw.LastRestartAt)
		if err != nil {
			return nil, fmt.Errorf("control socket: status timestamp: %w", err)
		}
		st.LastRestartAt = t
	}
	if raw.LastCrashAt != "" {
		t, err := time.Parse(time.RFC3339, raw.LastCrashAt)
		if err != nil {
			return nil, fmt.Errorf("control socket: status crash timestamp: %w", err)
		}
		st.LastCrashAt = t
	}
	return st, nil
}

// Restart requests a child restart with a closed-enum reason (A.4
// invariant 2) and the SIGTERM→SIGKILL grace in seconds.
// Restart posts a `restart` request. The supervisor answers
// SYNCHRONOUSLY — only after the full SIGTERM→grace→respawn window
// (defaultRestartGrace is 5s, and callers may ask for up to 300) — so
// this call arms a deadline that COVERS the restart window, not the
// client's 2s default: a real restart routinely exceeds 2s, and a
// deadline error here would make the outcome unobservable to the
// caller (socketReloadProc's restart/suppress counters key off this
// response). The ctx bounds dialing AND caps the total wait.
func (c *controlClient) Restart(ctx context.Context, reason string, graceSeconds int) (*controlRestartResult, error) {
	deadline := restartCallBudget(graceSeconds)
	if d, ok := ctx.Deadline(); ok && time.Until(d) < deadline {
		deadline = time.Until(d)
	}
	res, err, _ := c.callDeadline(ctx, "restart", map[string]any{
		"reason":        reason,
		"grace_seconds": graceSeconds,
	}, deadline)
	if err != nil {
		return nil, err
	}
	r := &controlRestartResult{}
	_ = json.Unmarshal(mustMarshal(res), r)
	return r, nil
}

// restartCallBudget is the conn deadline for a synchronous restart
// round trip: the requested grace window plus fixed slack for the
// spawn-time pull and process setup, clamped to a sane ceiling.
func restartCallBudget(graceSeconds int) time.Duration {
	grace := time.Duration(graceSeconds) * time.Second
	if grace <= 0 {
		grace = defaultRestartGrace
	}
	budget := grace + 10*time.Second
	if budget > 90*time.Second {
		budget = 90 * time.Second
	}
	return budget
}

// SupervisorSpawnStatus is the status method's terminal spawn fields
// (US-70.1): the rev the child actually spawned with (I4) and the active
// degrade reason (I10, "" healthy).
type SupervisorSpawnStatus struct {
	SpawnedRev string `json:"spawned_rev"`
	Degraded   string `json:"degraded"`
}

// SpawnStatus fetches the supervisor's terminal spawn state via the
// control socket's status method.
func (c *controlClient) SpawnStatus(ctx context.Context) (*SupervisorSpawnStatus, error) {
	res, err := c.call(ctx, "status", map[string]any{})
	if err != nil {
		return nil, err
	}
	out := &SupervisorSpawnStatus{}
	_ = json.Unmarshal(mustMarshal(res), out)
	return out, nil
}

// SpawnEnv stores the composed child env for the NEXT spawn (US-0.2(a):
// memory-only, write-only — there is deliberately no read-back).
func (c *controlClient) SpawnEnv(ctx context.Context, env map[string]string) error {
	_, err := c.call(ctx, "spawn_env", map[string]any{"env": env})
	return err
}

// RefreshFilesResult is the refresh_files method's outcome: whether a
// files set was applied and its terminal revision ("" when degraded —
// check FilesState for the reason code).
type RefreshFilesResult struct {
	Applied    bool   `json:"applied"`
	FilesRev   string `json:"files_rev"`
	FilesState string `json:"files_state"`
}

// RefreshFiles tells the supervisor to re-pull the staged spawn-files
// manifest and apply it WITHOUT restarting the child (file-class
// live-reload path, #1244).
func (c *controlClient) RefreshFiles(ctx context.Context) (*RefreshFilesResult, error) {
	res, err := c.call(ctx, "refresh_files", map[string]any{})
	if err != nil {
		return nil, err
	}
	out := &RefreshFilesResult{}
	_ = json.Unmarshal(mustMarshal(res), out)
	return out, nil
}

// QuarantineAgentConfig invokes the agent_config_quarantine method —
// the 2026-12-13 incident's cross-uid escalation: the uid-1000
// supervisor side moves the foreign-owned file blocking one of the
// AgentConfigWriter's config paths into the harness dir's
// .agentd-quarantine/ subtree, answering with the destination (the
// conflict record surfaces both the original path and where the
// user's file now lives). The method_unknown error class is the
// mixed-fleet semantics of a pre-capability supervisor binary: the
// caller records the typed conflict, surfaces it, and retries the
// next pass — never silently swallows it.
func (c *controlClient) QuarantineAgentConfig(ctx context.Context, path string) (string, error) {
	res, err := c.call(ctx, "agent_config_quarantine", map[string]any{"path": path})
	if err != nil {
		return "", err
	}
	dest, _ := res["quarantinedTo"].(string)
	if dest == "" {
		return "", fmt.Errorf("agent_config_quarantine: supervisor answered without a quarantine destination")
	}
	return dest, nil
}

// UploadApply invokes the design-0060 upload_apply method: the
// supervisor streams the staged object onto the PVC. A closed-enum
// supervisor error returns *uploadApplyError; transport errors wrap
// (the caller's timeout class maps to 504).
func (c *controlClient) UploadApply(ctx context.Context, req uploadApplyRequest) (*uploadApplyResult, *uploadApplyError) {
	// The connection is held through the supervisor's copy (design 0060
	// §3.3) — the caller's ctx deadline (the apply timeout) IS the bound;
	// the 2s control-plane default does not apply to this one long-held
	// call. Only a deadline-less ctx falls back to the default.
	timeout := c.timeout
	ctxDerived := false
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
		ctxDerived = true
	}
	res, err, deadlineFired := c.callDeadline(ctx, "upload_apply", map[string]any{
		"upload_id":   req.UploadID,
		"staged_name": req.StagedName,
		"size":        req.Size,
		"sha256":      req.SHA256,
		"target_name": req.TargetName,
	}, timeout)
	if err != nil {
		// Deterministic §3.3 classification, no clock race: a deadline
		// expiry on a deadline WE derived from the apply ctx is the
		// timeout class by construction (the conn deadline and the apply
		// budget are the same clock arm); a live ctx with a transport
		// failure is an ordinary transport error; the supervisor's
		// closed enum rides the wire error.
		if ctxDerived && deadlineFired {
			cause := ctx.Err()
			if cause == nil {
				cause = context.DeadlineExceeded // the conn arm fired a hair early
			}
			return nil, &uploadApplyError{Code: "transport", Message: err.Error(), cause: cause}
		}
		if ctx.Err() != nil {
			return nil, &uploadApplyError{Code: "transport", Message: err.Error(), cause: ctx.Err()}
		}
		var ce *controlClientError
		if errors.As(err, &ce) {
			return nil, &uploadApplyError{Code: ce.ctl.Code, Message: ce.ctl.Message}
		}
		return nil, &uploadApplyError{Code: "transport", Message: err.Error(), cause: err}
	}
	out := &uploadApplyResult{}
	_ = json.Unmarshal(mustMarshal(res), out)
	return out, nil
}

// Metrics returns the workspace container's cgroup numbers (A.2).
func (c *controlClient) Metrics(ctx context.Context) (*cgroupMetrics, error) {
	res, err := c.call(ctx, "metrics", map[string]any{})
	if err != nil {
		return nil, err
	}
	wrapper := struct {
		Cgroup *cgroupMetrics `json:"cgroup"`
	}{}
	if err := json.Unmarshal(mustMarshal(res), &wrapper); err != nil {
		return nil, fmt.Errorf("control socket: metrics decode: %w", err)
	}
	if wrapper.Cgroup == nil {
		wrapper.Cgroup = &cgroupMetrics{}
	}
	return wrapper.Cgroup, nil
}

// controlVitals is one instant supervisor-side observation of the
// supervised child (#1632 fix #1). ChildPID identifies the sample — the
// caller compares two observations and treats any pid change as a
// restart-in-flight (delta across two processes is garbage).
type controlVitals struct {
	ChildPID    int     `json:"child_pid"`
	CPUTicks    float64 `json:"cpu_ticks"`
	ThrottledUS float64 `json:"cgroup_throttled_us"`
}

// Vitals fetches one instant vitals sample. Errors (method_unknown on
// an older supervisor, vitals_unavailable, transport) are the caller's
// "evidence unavailable" signal — never fatal.
func (c *controlClient) Vitals(ctx context.Context) (*controlVitals, error) {
	res, err := c.call(ctx, "vitals", map[string]any{})
	if err != nil {
		return nil, err
	}
	v := &controlVitals{}
	if err := json.Unmarshal(mustMarshal(res), v); err != nil {
		return nil, fmt.Errorf("control socket: vitals decode: %w", err)
	}
	return v, nil
}

func mustMarshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return data
}

// DiskRecover invokes the #1601 disk_recover method: the supervisor
// sweeps allowlisted caches with the RW PVC view. The engine's sentinel
// errors (ErrBusy / ErrNoUsage) ride the closed error-code enum back as
// typed errors so the sidecar's HTTP handler maps them to 409/503
// exactly as the in-process path does. The caller's ctx deadline (the
// handler's diskRecoverTimeout arm) is the bound — the 2s default does
// not apply to this long-held call (upload_apply discipline).
func (c *controlClient) DiskRecover(ctx context.Context, req diskrecovery.Request) (diskrecovery.Report, error) {
	timeout := c.timeout
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	res, err, _ := c.callDeadline(ctx, "disk_recover", map[string]any{
		"dry_run":      req.DryRun,
		"target_ratio": req.TargetRatio,
	}, timeout)
	if err != nil {
		var ce *controlClientError
		if errors.As(err, &ce) {
			switch ce.ctl.Code {
			case "busy":
				return diskrecovery.Report{}, diskrecovery.ErrBusy
			case "no_usage":
				return diskrecovery.Report{}, diskrecovery.ErrNoUsage
			case "timeout":
				// Review r1 F5: the supervisor's ctx-deadline class must
				// surface as 504 through the sidecar, not a generic 500.
				return diskrecovery.Report{}, fmt.Errorf("disk recovery timed out on the supervisor: %w", context.DeadlineExceeded)
			}
		}
		if ctx.Err() != nil {
			return diskrecovery.Report{}, ctx.Err()
		}
		return diskrecovery.Report{}, err
	}
	out := diskrecovery.Report{}
	if uerr := json.Unmarshal(mustMarshal(res), &out); uerr != nil {
		return diskrecovery.Report{}, uerr
	}
	return out, nil
}
