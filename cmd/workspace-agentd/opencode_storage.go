// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// opencode_storage.go — tsk-rainy-gondola-exhales: the maintenance job
// for the opencode data dir ($XDG_DATA_HOME/opencode =
// /workspace/.local/opencode). The engine (pkg/ocstorage) documents the
// layout and the safety rules; this file is the agentd surface:
//
//   - WHERE it runs (the disk_recover/fs_audit topology): the engine
//     needs the uid-1000 RW view of the PVC (the db and the snapshot
//     repos are 0600/0700 uid 1000). Single-container: in-process.
//     Sidecar: forwarded over the control socket to the supervisor
//     (methods storage_report / storage_gc). The sidecar owns the
//     triggers (it has the session tracker = the idle oracle, the MCP
//     tools and the scraped /metrics); the supervisor owns the bytes.
//   - WHEN: (1) periodically (opencodeStorageInterval), deferred while
//     any session is busy (the tracker oracle the restart deferral
//     trusts), polled at opencodeStorageIdleRecheck until idle;
//     (2) after a session delete through agentd (delete_session,
//     session_delete_bulk, the workflow delete leg — one hook,
//     notifyOpencodeSessionDeleted), debounced, snapshot-only;
//     (3) OFFLINE in the opencode supervisor's pre-spawn window (the
//     previous child reaped, the next not built): the only place the
//     one-time auto_vacuum conversion VACUUM may run; (4) on demand via
//     the workspace_storage_gc MCP tool.
//   - The socket never carries an Offline pass: only the in-process
//     pre-spawn hook, which runs between children by construction, can
//     ask for one.
//
// Composition with the session anti-entropy work (tsk-marble-rosemary-
// dines / tsk-rich-thimble-wounds): the snapshot keep-set is computed
// from opencode's OWN session table, not from any platform index, so
// every deletion path — agentd's tools, the API's proxy delete, a
// reconcile reap — is covered by the next periodic pass; the agentd
// delete paths additionally fire notifyOpencodeSessionDeleted for an
// immediate pass. A future anti-entropy reap executed through agentd
// calls the same hook (the one wiring point).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/ocstorage"
)

const (
	opencodeStorageFirstDelay  = 5 * time.Minute
	opencodeStorageInterval    = 30 * time.Minute
	opencodeStorageIdleRecheck = time.Minute
	opencodeStorageDebounce    = 5 * time.Second
	opencodeStorageTimeout     = 120 * time.Second
	opencodeStoragePreSpawnCap = 75 * time.Second

	// envOpencodeOutputMaxAgeDays configures the shell/ + tool-output/
	// age-out (whole days, default 7 — opencode's own tool-output
	// retention).
	envOpencodeOutputMaxAgeDays = "AGENTD_OPENCODE_OUTPUT_MAX_AGE_DAYS"
)

// opencodeDataDir resolves $XDG_DATA_HOME/opencode with the same
// default the spawn env applies (managed_process.go opencodeChildEnv).
func opencodeDataDir() string {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = "/workspace/.local"
	}
	return filepath.Join(base, "opencode")
}

// opencodeOutputMaxAge parses the age-out knob; invalid/absent → default.
func opencodeOutputMaxAge() time.Duration {
	if v := os.Getenv(envOpencodeOutputMaxAgeDays); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour
		}
	}
	return ocstorage.DefaultOutputMaxAge
}

// opencodeStorageEngine is the execution seam: the in-process engine,
// the socket forwarder (sidecar), or a fake in tests.
type opencodeStorageEngine interface {
	Report(ctx context.Context) (ocstorage.Report, error)
	GC(ctx context.Context, opts ocstorage.GCOptions) (ocstorage.GCResult, error)
}

// newLocalOpencodeStorageEngine builds the in-process engine over the
// real data dir (single-container mode, the supervisors' socket side,
// the pre-spawn hook).
func newLocalOpencodeStorageEngine() *ocstorage.Engine {
	return ocstorage.New(ocstorage.Config{DataDir: opencodeDataDir(), OutputMaxAge: opencodeOutputMaxAge()})
}

// localOpencodeStorage is the process-wide in-process engine (one
// mutex per process: the pre-spawn hook and socket passes serialize).
var localOpencodeStorage = sync.OnceValue(newLocalOpencodeStorageEngine)

// opencodeStoragePreSpawnEnabled gates the pre-spawn hook (TestMain
// disables it: package tests run supervisor loops inside real pods,
// whose XDG_DATA_HOME is the live data dir).
var opencodeStoragePreSpawnEnabled = true

// liveOpencodeStorage is the engine the MCP tools, the loop and the
// delete hook use — set at server wiring (nil = unwired).
var liveOpencodeStorage atomic.Value // holds opencodeStorageEngine

func setOpencodeStorageEngine(e opencodeStorageEngine) {
	if e != nil {
		liveOpencodeStorage.Store(&e)
	}
}

func opencodeStorage() opencodeStorageEngine {
	if p, ok := liveOpencodeStorage.Load().(*opencodeStorageEngine); ok && p != nil {
		return *p
	}
	return nil
}

// --- metrics -------------------------------------------------------------

var (
	opencodeStorageBytes = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "workspace_agentd_opencode_storage_bytes",
		Help: "Bytes in the opencode data dir by category (snapshot, database, database_wal, shell_output, tool_output, log, other), from the last storage report.",
	}, []string{"category"})
	opencodeStorageFreed = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "workspace_agentd_opencode_storage_gc_freed_bytes_total",
		Help: "Bytes freed by opencode storage GC passes, by category.",
	}, []string{"category"})
	opencodeStoragePasses = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "workspace_agentd_opencode_storage_gc_passes_total",
		Help: "opencode storage GC passes by trigger and outcome (ok|error|busy|unwired).",
	}, []string{"trigger", "outcome"})
)

func recordOpencodeStorageReport(r ocstorage.Report) {
	for _, c := range ocstorage.Categories {
		opencodeStorageBytes.WithLabelValues(c).Set(float64(r.Categories[c].Bytes))
	}
}

func recordOpencodeStorageGC(trigger string, res ocstorage.GCResult, err error) {
	outcome := "ok"
	switch {
	case errors.Is(err, ocstorage.ErrBusy):
		outcome = "busy"
	case err != nil:
		outcome = "error"
	}
	opencodeStoragePasses.WithLabelValues(trigger, outcome).Inc()
	for c, b := range res.FreedByCategory {
		if b > 0 {
			opencodeStorageFreed.WithLabelValues(c).Add(float64(b))
		}
	}
}

// runOpencodeStoragePass runs one pass through eng, records metrics and
// logs. The report after the pass refreshes the size gauges.
func runOpencodeStoragePass(ctx context.Context, eng opencodeStorageEngine, opts ocstorage.GCOptions) (ocstorage.GCResult, error) {
	if eng == nil {
		opencodeStoragePasses.WithLabelValues(opts.Trigger, "unwired").Inc()
		return ocstorage.GCResult{}, errors.New("opencode storage engine unwired")
	}
	ctx, cancel := context.WithTimeout(ctx, opencodeStorageTimeout)
	defer cancel()
	res, err := eng.GC(ctx, opts)
	recordOpencodeStorageGC(opts.Trigger, res, err)
	if err != nil {
		if !errors.Is(err, ocstorage.ErrBusy) {
			log.Warn("opencode storage: pass failed", zap.String("trigger", opts.Trigger), zap.Error(err))
		}
		return res, err
	}
	if res.BytesFreed > 0 || len(res.Errors) > 0 {
		log.Info("opencode storage: pass done", zap.String("trigger", opts.Trigger),
			zap.Int64("bytes_freed", res.BytesFreed), zap.Int("snapshot_repos_removed", res.SnapshotReposRemoved),
			zap.Int64("output_files_removed", res.OutputFilesRemoved), zap.Strings("errors", res.Errors))
	}
	if rep, rerr := eng.Report(ctx); rerr == nil {
		recordOpencodeStorageReport(rep)
	}
	return res, nil
}

// --- session-delete hook ---------------------------------------------------

// opencodeSessionDeleted is the debounce channel the loop drains.
var opencodeSessionDeleted = make(chan struct{}, 1)

// notifyOpencodeSessionDeleted is THE session-delete hook: every agentd
// path that deletes an opencode session calls it after a successful
// delete. Non-blocking; bursts (a bulk delete) coalesce into one pass.
func notifyOpencodeSessionDeleted() {
	select {
	case opencodeSessionDeleted <- struct{}{}:
	default:
	}
}

// runOpencodeStorageLoop owns the periodic + delete-triggered passes.
// busy is the idle oracle (nil = always idle).
func runOpencodeStorageLoop(ctx context.Context, eng opencodeStorageEngine, busy func() bool) {
	runOpencodeStorageLoopTimed(ctx, eng, busy, opencodeStorageFirstDelay, opencodeStorageInterval, opencodeStorageIdleRecheck, opencodeStorageDebounce)
}

func runOpencodeStorageLoopTimed(ctx context.Context, eng opencodeStorageEngine, busy func() bool, first, interval, recheck, debounce time.Duration) {
	if eng == nil {
		return
	}
	isBusy := func() bool { return busy != nil && busy() }
	periodic := time.NewTimer(first)
	defer periodic.Stop()
	var debounceC <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-opencodeSessionDeleted:
			if debounceC == nil {
				debounceC = time.After(debounce)
			}
		case <-debounceC:
			debounceC = nil
			// Snapshot-only: no DB write lock, safe beside busy sessions.
			_, _ = runOpencodeStoragePass(ctx, eng, ocstorage.GCOptions{Trigger: "session_delete", SkipDB: true, SkipOutputs: true})
		case <-periodic.C:
			if isBusy() {
				periodic.Reset(recheck)
				continue
			}
			_, _ = runOpencodeStoragePass(ctx, eng, ocstorage.GCOptions{Trigger: "periodic"})
			periodic.Reset(interval)
		}
	}
}

// opencodeStoragePreSpawn is the OFFLINE pass, run by the opencode
// supervisor loop before each child build (the previous child has been
// reaped — managedProcess.supervise). Bounded; never blocks a spawn
// beyond opencodeStoragePreSpawnCap; the engine still refuses the
// VACUUM when any process holds the db open.
func opencodeStoragePreSpawn() {
	if !opencodeStoragePreSpawnEnabled {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), opencodeStoragePreSpawnCap)
	defer cancel()
	res, err := localOpencodeStorage().GC(ctx, ocstorage.GCOptions{Trigger: "pre_spawn", Offline: true})
	if err != nil {
		if log != nil {
			log.Warn("opencode storage: pre-spawn pass failed", zap.Error(err))
		}
		return
	}
	if log != nil && (res.BytesFreed > 0 || len(res.Errors) > 0) {
		log.Info("opencode storage: pre-spawn pass", zap.Int64("bytes_freed", res.BytesFreed),
			zap.Any("databases", res.Databases), zap.Strings("errors", res.Errors))
	}
}

// --- MCP tools -------------------------------------------------------------

// dispatchSplitOutTool is callMCPTool's single pre-switch hop over the
// split-out tool families (harness tools, storage tools).
func dispatchSplitOutTool(ctx context.Context, password, name string, args map[string]any) (string, bool, error) {
	if out, handled, err := dispatchHarnessTool(ctx, name, args); handled {
		return out, handled, err
	}
	if out, handled, err := dispatchOrchestratorTool(ctx, password, name, args); handled {
		return out, handled, err
	}
	return dispatchStorageTool(ctx, name)
}

// dispatchStorageTool routes the two storage tools (split out of
// callMCPTool's switch, the dispatchHarnessTool precedent).
func dispatchStorageTool(ctx context.Context, name string) (string, bool, error) {
	switch name {
	case "workspace_storage_report":
		out, err := mcpWorkspaceStorageReport(ctx)
		return out, true, err
	case "workspace_storage_gc":
		out, err := mcpWorkspaceStorageGC(ctx)
		return out, true, err
	}
	return "", false, nil
}

func mcpWorkspaceStorageReport(ctx context.Context) (string, error) {
	eng := opencodeStorage()
	if eng == nil {
		return "", errors.New("workspace storage report is unavailable on this pod (engine unwired)")
	}
	ctx, cancel := context.WithTimeout(ctx, opencodeStorageTimeout)
	defer cancel()
	rep, err := eng.Report(ctx)
	if err != nil {
		if errors.Is(err, ocstorage.ErrBusy) {
			return "", errors.New("a storage pass is running — retry in a minute")
		}
		return "", fmt.Errorf("storage report failed: %w", err)
	}
	recordOpencodeStorageReport(rep)
	out, _ := json.Marshal(rep)
	return string(out), nil
}

func mcpWorkspaceStorageGC(ctx context.Context) (string, error) {
	eng := opencodeStorage()
	if eng == nil {
		return "", errors.New("workspace storage GC is unavailable on this pod (engine unwired)")
	}
	// Manual: the caller's own turn is busy by definition, so the idle
	// gate would always skip the DB; the online DB step is bounded
	// (small incremental_vacuum transactions under opencode's 5s
	// busy_timeout), so a manual pass runs it.
	res, err := runOpencodeStoragePass(ctx, eng, ocstorage.GCOptions{Trigger: "manual"})
	if err != nil {
		if errors.Is(err, ocstorage.ErrBusy) {
			return "", errors.New("a storage pass is already running — retry in a minute")
		}
		return "", fmt.Errorf("storage GC failed: %w", err)
	}
	out, _ := json.Marshal(res)
	return string(out), nil
}

// --- control socket (sidecar → supervisor) --------------------------------

// socketOpencodeStorage forwards to the supervisor.
type socketOpencodeStorage struct {
	client interface {
		StorageReport(ctx context.Context) (ocstorage.Report, error)
		StorageGC(ctx context.Context, opts ocstorage.GCOptions) (ocstorage.GCResult, error)
	}
}

func (s socketOpencodeStorage) Report(ctx context.Context) (ocstorage.Report, error) {
	if s.client == nil {
		return ocstorage.Report{}, errors.New("opencode storage: no control client wired")
	}
	return s.client.StorageReport(ctx)
}

func (s socketOpencodeStorage) GC(ctx context.Context, opts ocstorage.GCOptions) (ocstorage.GCResult, error) {
	if s.client == nil {
		return ocstorage.GCResult{}, errors.New("opencode storage: no control client wired")
	}
	opts.Offline = false // never over the wire
	return s.client.StorageGC(ctx, opts)
}

func (s *controlSocketServer) storageControlResult(req controlRequest, conn net.Conn, v any, err error) controlResponse {
	if conn != nil {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	}
	if err != nil {
		code := "internal"
		switch {
		case errors.Is(err, ocstorage.ErrBusy):
			code = "busy"
		case errors.Is(err, context.DeadlineExceeded):
			code = "timeout"
		}
		return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID), Error: &controlError{Code: code, Message: err.Error()}}
	}
	var result map[string]any
	if uerr := json.Unmarshal(mustMarshal(v), &result); uerr != nil {
		return s.errResp(req.ID, "internal", uerr.Error())
	}
	return controlResponse{V: controlProtocolVersion, ID: idOr(req.ID), Result: result}
}

// storageReportControlMethod: no params; result = ocstorage.Report.
func (s *controlSocketServer) storageReportControlMethod(ctx context.Context, conn net.Conn, req controlRequest) controlResponse {
	if s.ocStorage == nil {
		return s.errResp(req.ID, "internal", "storage engine unwired")
	}
	mctx, cancel := context.WithTimeout(ctx, opencodeStorageTimeout)
	defer cancel()
	rep, err := s.ocStorage.Report(mctx)
	return s.storageControlResult(req, conn, rep, err)
}

// storageGCControlMethod: params {trigger, skip_db, skip_outputs,
// harness_busy}; an Offline pass is NOT expressible over the socket.
func (s *controlSocketServer) storageGCControlMethod(ctx context.Context, conn net.Conn, req controlRequest) controlResponse {
	if s.ocStorage == nil {
		return s.errResp(req.ID, "internal", "storage engine unwired")
	}
	var params struct {
		Trigger     string `json:"trigger"`
		SkipDB      bool   `json:"skip_db"`
		SkipOutputs bool   `json:"skip_outputs"`
		HarnessBusy bool   `json:"harness_busy"`
	}
	if req.Params != nil {
		if b, err := json.Marshal(req.Params); err != nil {
			return s.errResp(req.ID, "bad_request", "params not marshalable")
		} else if err := json.Unmarshal(b, &params); err != nil {
			return s.errResp(req.ID, "bad_request", "params must be {trigger string, skip_db bool, skip_outputs bool, harness_busy bool}: "+err.Error())
		}
	}
	mctx, cancel := context.WithTimeout(ctx, opencodeStorageTimeout)
	defer cancel()
	res, err := s.ocStorage.GC(mctx, ocstorage.GCOptions{
		Trigger: params.Trigger, SkipDB: params.SkipDB, SkipOutputs: params.SkipOutputs, HarnessBusy: params.HarnessBusy,
	})
	return s.storageControlResult(req, conn, res, err)
}

func (c *controlClient) storageCall(ctx context.Context, method string, params map[string]any, out any) error {
	timeout := opencodeStorageTimeout + 5*time.Second
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	res, err, _ := c.callDeadline(ctx, method, params, timeout)
	if err != nil {
		var ce *controlClientError
		if errors.As(err, &ce) {
			switch ce.ctl.Code {
			case "busy":
				return ocstorage.ErrBusy
			case "timeout":
				return fmt.Errorf("%s timed out on the supervisor: %w", method, context.DeadlineExceeded)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return json.Unmarshal(mustMarshal(res), out)
}

// StorageReport invokes storage_report on the supervisor.
func (c *controlClient) StorageReport(ctx context.Context) (ocstorage.Report, error) {
	var out ocstorage.Report
	err := c.storageCall(ctx, "storage_report", map[string]any{}, &out)
	return out, err
}

// StorageGC invokes storage_gc on the supervisor (never Offline).
func (c *controlClient) StorageGC(ctx context.Context, opts ocstorage.GCOptions) (ocstorage.GCResult, error) {
	var out ocstorage.GCResult
	err := c.storageCall(ctx, "storage_gc", map[string]any{
		"trigger":      opts.Trigger,
		"skip_db":      opts.SkipDB,
		"skip_outputs": opts.SkipOutputs,
		"harness_busy": opts.HarnessBusy,
	}, &out)
	return out, err
}
