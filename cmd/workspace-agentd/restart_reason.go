// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
)

// RestartReasonMarkerPath is the PVC-backed path where agentd writes a
// marker file recording WHY opencode was restarted. The file persists
// across pod restarts so the next boot can surface the reason to the
// operator. Written to /workspace (PVC subPath: workspace). The OOM-
// specific marker that previously lived alongside this file was removed
// (worklog 371 H5) — it had zero read-side consumers and the reason="oom"
// entry in this marker subsumes its useful information.
const RestartReasonMarkerPath = "/workspace/.opencode-restart-reason"

// SidecarRestartMarkerPath is defined in pkg/agentd (types.go) — the
// controller stamps the same string into both containers' env. Markers
// under it are 0640 (cross-uid, shared group).
const SidecarRestartMarkerPath = agentd.SidecarRestartMarkerPath

// markerPathFromEnv resolves the active marker path: the
// LLMSAFESPACES_RESTART_MARKER_PATH env (set on both containers by the
// controller when agentdSidecar is enabled) overrides the single-
// container default. Env unset → today's behavior, byte-identical.
func markerPathFromEnv() string {
	if p := os.Getenv("LLMSAFESPACES_RESTART_MARKER_PATH"); p != "" {
		return p
	}
	return RestartReasonMarkerPath
}

// restartReasonStaleThreshold is how old a marker may be before the
// boot-time reader treats it as "stale" (likely unrelated to this boot,
// e.g. a crash hours ago surfaced by an unrelated node drain). Stale
// markers are logged at Debug with an attribution caveat instead of Info.
const restartReasonStaleThreshold = 10 * time.Minute

// Restart reason constants. These are used as metric labels and marker
// file values, so they must be consistent across all call sites.
const (
	// RestartReasonHealthWatchdog is recorded when the health-watchdog
	// detects opencode is hung and triggers a restart.
	RestartReasonHealthWatchdog = "health_watchdog"

	// RestartReasonHealthWatchdogUnknownEpisode (#1632 fix #2) is
	// recorded when a CONTINUOUS UNKNOWN-episode crosses
	// watchdogUnknownEpisodeBound and the watchdog escalates to a
	// bounded soft restart — the evidence channel itself was unavailable
	// (sidecar /proc topology, dead control socket), so suppressing
	// forever would mean hanging forever. Distinct from
	// health_watchdog so operators can tell corroboration-less
	// escalation from a corroborated dead-listener kill in metrics and
	// boot-time marker reads.
	RestartReasonHealthWatchdogUnknownEpisode = "health_watchdog_unknown_episode"

	// RestartReasonRelayInjector (#1801) is recorded when the relay
	// injector (boot-time injection or a re-arm cycle) restarts opencode
	// to apply relay config — the single-container kill leg that goes
	// through the session-aware restart decision. The same string is a
	// member of the control socket's closed reason enum (control_
	// socket.go), so supervisor- and agentd-side attributions agree.
	RestartReasonRelayInjector = "relay_injector"

	// RestartReasonPromptPathWedge (#2045) is recorded when the
	// prompt-path admission canary declares a wedge suspect (≥3
	// message-admission timeouts on one session in 10 minutes) and
	// requests a supervised restart through the same session-aware
	// decision path — the recovery empirically validated against the
	// Nov 13-15 2026 incident (opencode HTTP-healthy, one session's
	// prompt pipeline dead). The same string is a member of the control
	// socket's closed reason enum (control_socket.go); the restart
	// log's reason additionally carries the offending session id(s).
	RestartReasonPromptPathWedge = "prompt_path_wedge"
)

// The armed-restart deadline (the liveness fix for the 05:14 armed-
// but-not-executed marker class; spec/tla/SessionPropagation.tla,
// ArmedResolves): when the restart controller arms (the session-aware
// decision defers), it sets a bounded TTL alongside the flag; the
// supervisor's sweep enforces it — EXECUTE the restart (the
// conservative default) or CLEAR the arm (the operator's policy).
// SILENT persistence is not an option: the typed outcome rides this
// marker (the restart class's own reason stays the marker's reason;
// the deadline record is additive).
const (
	// RestartDeadlinePolicyExecute is the conservative default: at the
	// deadline the armed restart fires (interrupt-first, via the force
	// path) — the restart the operator armed happens.
	RestartDeadlinePolicyExecute = "execute"
	// RestartDeadlinePolicyClear is the operator's alternative: at the
	// deadline the arm retires WITHOUT restarting, its typed reason on
	// the marker — loud, never silent.
	RestartDeadlinePolicyClear = "clear"
)

// The deadline outcome vocabulary — the typed reasons. Empty ("") is
// the live arm (the 05:14 on-disk shape: armed, outcome pending).
const (
	// RestartDeadlineOutcomeExecuted: the arm resolved before the
	// deadline — the idle window fired it, or the stall force path.
	RestartDeadlineOutcomeExecuted = "executed"
	// RestartDeadlineOutcomeExecutedOnDeadline: the sweep's execute leg
	// fired at the deadline (the conservative default).
	RestartDeadlineOutcomeExecutedOnDeadline = "executed_on_deadline"
	// RestartDeadlineOutcomeClearedOnDeadline: the sweep's clear leg
	// retired the arm at the deadline with this typed reason.
	RestartDeadlineOutcomeClearedOnDeadline = "cleared_on_deadline"
)

// The TTL knob: configurable, bounded. The env is seconds; every
// configuration — absent, garbage, zero, negative, or out of range —
// lands inside [minRestartArmTTL, maxRestartArmTTL]: no operator knob
// can reintroduce the unbounded arm (that is the liveness hole the
// deadline closes). The default (24h) sits far beyond #1342's longest
// legitimate progressing turn (the 2026-09-11 incident's 30+ minute
// bash commands) — the deadline is a liveness backstop, not a
// turn-length policy; operators tighten it per workload.
const (
	restartArmTTLEnv = "LLMSAFESPACES_RESTART_ARM_TTL_SECONDS"

	defaultRestartArmTTL = 24 * time.Hour
	minRestartArmTTL     = 1 * time.Minute
	maxRestartArmTTL     = 24 * time.Hour
)

// restartDeadlinePolicyEnv selects the deadline's outcome policy.
const restartDeadlinePolicyEnv = "LLMSAFESPACES_RESTART_DEADLINE_POLICY"

// restartReason is the on-disk JSON shape of the restart-reason marker.
// The shape is exactly {reason, timestamp, secretNames} per the US-44.7
// spec. SecretNames is omitted from the file when empty. Deadline is
// the additive armed-restart deadline record (the liveness fix): set
// at ARM time, resolved at outcome time; omitted entirely for
// immediate-restart classes (crash, oom, watchdog) that never arm —
// the old marker shape is byte-identical for them.
type restartReason struct {
	Reason      string           `json:"reason"`
	Timestamp   string           `json:"timestamp"`
	SecretNames []string         `json:"secretNames,omitempty"`
	Deadline    *restartDeadline `json:"deadline,omitempty"`
}

// restartDeadline is the marker's deadline record: the typed reason
// that rides the restart marker. ArmedAt/TtlSeconds/Policy are the arm
// (set alongside the flag); Outcome/OutcomeAt are the resolution —
// empty while the arm is live. Timestamps are RFC3339 (the marker's
// house shape); an unparseable ArmedAt reads as expired (the safe
// fallback — never misattribute a resolved restart to a live arm).
type restartDeadline struct {
	ArmedAt    string `json:"armedAt"`
	TtlSeconds int    `json:"ttlSeconds"`
	Policy     string `json:"policy"`
	Outcome    string `json:"outcome,omitempty"`
	OutcomeAt  string `json:"outcomeAt,omitempty"`
}

// writeRestartReasonMarker writes a JSON marker file recording the reason
// opencode is about to be restarted. Creates the parent directory
// (MkdirAll 0750) and writes the file (0600).
//
// Callers that want real-time visibility should follow a successful write
// with logRestartReasonAtWrite; the on-disk marker is the persistent
// counterpart consumed by logRestartReason on the next pod boot.
//
// M3 (worklog 371) known limitation: the marker records "a restart was
// REQUESTED", not "a restart COMPLETED". When the session-aware restart
// defers (secrets.go makeSessionAwareRestartDecision) and the pod dies
// before the deferred restart fires (e.g. node drain, OOM kill of agentd
// itself), the next boot logs a restart-reason that did not actually
// occur on the previous run. This is accepted because:
//   - The marker is written at DECISION time, which is when the credential
//     change became relevant — operationally the right attribution.
//   - The 10-minute stale threshold (restartReasonStaleThreshold) partially
//     mitigates: a marker older than 10min at boot is logged at Debug with
//     an "may be unrelated to this boot" caveat.
//   - The real-time log (logRestartReasonAtWrite) is the primary surface;
//     the boot-time log is secondary.
//
// Moving the marker write to restart-completion time would lose it entirely
// if the pod died mid-restart (the worst time to lose attribution), so
// decision-time is the safer choice.
//
// The DEFERRED (armed) half of that limitation is now closed by the
// deadline record: the armed marker carries its outcome, and the boot
// reader (logRestartReason) enforces the born-red contract — an arm that
// never resolved past its TTL is LOUD, never the misattributed
// "opencode restarted" line (see armRestartDeadline/
// resolveRestartDeadlineOutcome).
func writeRestartReasonMarker(path, reason string, secretNames []string) error {
	return writeRestartMarkerFile(path, restartReason{
		Reason:      reason,
		Timestamp:   time.Now().UTC().Format(time.RFC3339),
		SecretNames: secretNames,
	})
}

// writeRestartMarkerFile writes the full marker shape (reason + the
// optional deadline record) with the cross-uid fallback discipline.
func writeRestartMarkerFile(path string, marker restartReason) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return fmt.Errorf("marshal restart-reason marker: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("create marker dir %s: %w", dir, err)
	}
	// 0640 (US-2): in sidecar mode the writers straddle uids (sidecar
	// 2000, supervisor 1000) with the pod's shared group 1000; in
	// single-container mode the group bit is inert.
	if err := os.WriteFile(path, data, 0640); err != nil { //nolint:gosec // G306: design 0051 — cross-uid marker (sidecar 2000 + supervisor 1000 writers, shared gid 1000)
		// Cross-uid rotation hole (2026-10-01): the shared marker path
		// sits in the STICKY /sandbox-runtime dir, and 0640 grants the
		// other writer group-READ, never write — so whichever uid wrote
		// the marker last owns it until the pod dies, and every write
		// from the other uid fails EACCES (the sticky bit also blocks
		// the unlink/rename that would otherwise replace it). Fall back
		// to a per-uid sibling (path + ".uid<N>"): the boot reader
		// resolves the NEWEST marker across both names, so attribution
		// survives while each writer stays inside its own file.
		fallback := fmt.Sprintf("%s.uid%d", path, os.Getuid())
		if ferr := os.WriteFile(fallback, data, 0640); ferr != nil { //nolint:gosec // G306: same cross-uid marker contract as the primary path
			return fmt.Errorf("write restart-reason marker %s (fallback %s): %w (fallback: %v)", path, fallback, err, ferr)
		}
	}
	return nil
}

// restartMarkerCandidates returns every marker file that could hold the
// freshest reason: the primary path plus any per-uid fallback siblings
// written when the primary was owned by the other container's uid.
func restartMarkerCandidates(path string) []string {
	candidates := []string{}
	if _, err := os.Stat(path); err == nil {
		candidates = append(candidates, path)
	}
	if uidFiles, err := filepath.Glob(path + ".uid*"); err == nil {
		candidates = append(candidates, uidFiles...)
	}
	return candidates
}

// newestRestartMarker picks the candidate with the most recent modtime —
// the other uid's fallback can be newer than a stale primary, and the
// freshest reason is the truthful attribution.
func newestRestartMarker(candidates []string) (string, bool) {
	newest, newestMod := "", int64(-1)
	for _, c := range candidates {
		fi, err := os.Stat(c)
		if err != nil || fi.IsDir() {
			continue
		}
		if fi.ModTime().UnixNano() > newestMod {
			newest, newestMod = c, fi.ModTime().UnixNano()
		}
	}
	return newest, newest != ""
}

// logRestartReasonAtWrite is the PRIMARY logging path: emit a real-time
// log line at the moment a restart is scheduled. This runs in-pod (in the
// supervisor/reload-handler goroutine), giving immediate visibility into
// why the restart is happening without waiting for the next pod boot.
//
// Level: Warn for oom (the most severe, action-required reason); Info for
// all other reasons (credential changes and crashes are expected, handled
// states).
//
// secretNames is included as a field only when non-nil/non-empty (so a
// crash/oom reason does not carry a meaningless empty array).
//
// The core parameter is injected (rather than using the package-global
// log) so tests can capture output via zaptest/observer.
func logRestartReasonAtWrite(reason string, secretNames []string, core zapcore.Core) {
	fields := []zap.Field{zap.String("reason", reason)}
	if len(secretNames) > 0 {
		fields = append(fields, zap.Strings("secretNames", secretNames))
	}
	logger := zap.New(core).With(fields...)
	if reason == "oom" {
		logger.Warn("opencode restart scheduled")
		return
	}
	logger.Info("opencode restart scheduled")
}

// readRestartReasonMarker reads and unmarshals the restart-reason marker.
// Returns (reason, true) on success. A missing file returns (zero, false)
// silently. A corrupt or unreadable file returns (zero, false) with a
// warning logged via the injected core — the marker must never fail the
// boot. When both the primary and per-uid fallback markers exist (the
// two-writer cross-uid reality of sidecar mode), the NEWEST wins.
func readRestartReasonMarker(path string, core zapcore.Core) (restartReason, bool) {
	logger := zap.New(core)
	// Resolve the freshest marker across the primary + fallback names;
	// remember which path won so failure logs name the real file.
	resolved := path
	if newest, ok := newestRestartMarker(restartMarkerCandidates(path)); ok {
		resolved = newest
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warn("restart-reason marker: failed to read",
				zap.String("path", resolved), zap.Error(err))
		}
		return restartReason{}, false
	}
	var r restartReason
	if err := json.Unmarshal(data, &r); err != nil {
		logger.Warn("restart-reason marker: corrupt JSON, ignoring",
			zap.String("path", resolved), zap.Error(err))
		return restartReason{}, false
	}
	return r, true
}

// restartArmTTLFromEnv resolves the armed-restart TTL: configurable,
// bounded. Unset → the default; garbage/zero/negative → the default
// (a one-line Warn — a misconfigured knob is persistent state, arms are
// rare); the value is clamped into [minRestartArmTTL, maxRestartArmTTL].
// No return value can be zero or unbounded: the arm is born bounded.
func restartArmTTLFromEnv() time.Duration {
	v := os.Getenv(restartArmTTLEnv)
	if v == "" {
		return defaultRestartArmTTL
	}
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		log.Warn("restart arm TTL: invalid LLMSAFESPACES_RESTART_ARM_TTL_SECONDS, using the default",
			zap.String("value", v),
			zap.Duration("default", defaultRestartArmTTL))
		return defaultRestartArmTTL
	}
	d := time.Duration(secs) * time.Second
	switch {
	case d < minRestartArmTTL:
		log.Warn("restart arm TTL: below the floor, clamped",
			zap.Duration("requested", d), zap.Duration("clamped", minRestartArmTTL))
		return minRestartArmTTL
	case d > maxRestartArmTTL:
		log.Warn("restart arm TTL: above the ceiling, clamped (the bound — no configured forever)",
			zap.Duration("requested", d), zap.Duration("clamped", maxRestartArmTTL))
		return maxRestartArmTTL
	default:
		return d
	}
}

// restartDeadlinePolicyFromEnv resolves the deadline's outcome policy:
// "execute" (the conservative default) or "clear" (the operator's
// choice). Anything else — including "silent" — refuses to the default:
// SILENT is not an option the operator can configure.
func restartDeadlinePolicyFromEnv() string {
	switch v := os.Getenv(restartDeadlinePolicyEnv); v {
	case RestartDeadlinePolicyClear:
		return RestartDeadlinePolicyClear
	case "", RestartDeadlinePolicyExecute:
		return RestartDeadlinePolicyExecute
	default:
		log.Warn("restart deadline policy: invalid LLMSAFESPACES_RESTART_DEADLINE_POLICY, using the conservative default",
			zap.String("value", v),
			zap.String("default", RestartDeadlinePolicyExecute))
		return RestartDeadlinePolicyExecute
	}
}

// armRestartDeadline stamps the arm on the newest restart-reason marker:
// the deadline record is set ALONGSIDE the flag (the model's Arm action
// — the arm is born bounded). It rides the marker the restart class
// wrote at ITS decision site; the class's reason is preserved.
//
// SUPERSEDE + KEY semantics (the shared marker is a single surface):
// overlapping arms are reachable — the restart decision runs outside
// applyMu (secrets.go), the wedge storm guard is a fire-rate limiter,
// not an overlap guard — so a SECOND arm may stamp while a first is
// live. The newest decision owns the marker (supersede); the returned
// armedAt string is each arm's IDENTITY on it, and resolutions stamp
// ONLY their own record (resolveRestartDeadlineOutcome) — a superseded
// arm no-ops its marker stamp (its Warn log and metric are still loud),
// and no arm can ever stamp another arm's live record.
//
// Fails loudly when there is no marker to ride (a future call site that
// forgot its decision-time write) — never invents a reason, never gates
// the restart: the marker is observability. Returns the key it stamped
// (or would have stamped — on error the key matches nothing, so that
// arm's resolutions safely no-op).
func armRestartDeadline(path string, ttl time.Duration, policy string) (string, error) {
	resolved := path
	if newest, ok := newestRestartMarker(restartMarkerCandidates(path)); ok {
		resolved = newest
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", fmt.Errorf("no restart-reason marker to arm at %s: %w", resolved, err)
	}
	var m restartReason
	if err := json.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("arm restart deadline: corrupt marker at %s: %w", resolved, err)
	}
	// RFC3339Nano: sub-second precision makes the key unique per arm —
	// two arms inside one second are distinct records, never one alias.
	key := time.Now().UTC().Format(time.RFC3339Nano)
	m.Deadline = &restartDeadline{
		ArmedAt:    key,
		TtlSeconds: int(ttl / time.Second),
		Policy:     policy,
	}
	return key, writeRestartMarkerFile(path, m)
}

// resolveRestartDeadlineOutcome stamps the arm's resolution — the typed
// reason riding the marker (never silent). KEYED to the arm: only the
// record whose ArmedAt matches the caller's arm key is stamped, so an
// arm whose record a newer decision superseded no-ops — one arm can
// never stamp another arm's live record. Write-once: an already-stamped
// outcome is preserved (the truthful attribution of the FIRST
// resolution). A marker without a deadline record (crash/oom/watchdog —
// the immediate-restart classes) is untouched; a missing marker is a
// no-op (the enforcement's log is the loud channel then).
func resolveRestartDeadlineOutcome(path, armedAt, outcome string) error {
	resolved := path
	if newest, ok := newestRestartMarker(restartMarkerCandidates(path)); ok {
		resolved = newest
	}
	data, err := os.ReadFile(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("resolve restart deadline: read %s: %w", resolved, err)
	}
	var m restartReason
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("resolve restart deadline: corrupt marker at %s: %w", resolved, err)
	}
	if m.Deadline == nil || m.Deadline.Outcome != "" || m.Deadline.ArmedAt != armedAt {
		// Not this arm's live record: superseded or already resolved —
		// never stamp another arm's marker.
		return nil
	}
	m.Deadline.Outcome = outcome
	m.Deadline.OutcomeAt = time.Now().UTC().Format(time.RFC3339Nano)
	return writeRestartMarkerFile(path, m)
}

// logRestartReason is the boot-time reader: read the marker left by the
// previous run, log the reason, then delete the file (one-shot — the
// reason is consumed on first boot). A missing marker is a silent no-op.
// Deletion errors are ignored: a stale marker only causes a duplicate log
// line on the next boot, which is harmless.
//
// FRESH vs STALE: because main() runs once per agentd PROCESS (per pod
// boot), an in-pod supervisor respawn (crash/oom/secrets) does NOT re-run
// this function — the real-time log for those comes from
// logRestartReasonAtWrite at write time. This boot-time log is the
// SECONDARY surface. A marker older than restartReasonStaleThreshold is
// treated as stale (the pod may be booting for an unrelated reason, e.g.
// a node drain days after a crash) and logged at Debug with an attribution
// caveat instead of Info, so stale markers do not pollute the Info stream
// with misleading attribution.
//
// The born-red contract (the armed-restart deadline): a marker whose arm
// never resolved PAST its TTL is the 05:14 shape — the restart never
// executed, and the pre-fix reader misattributed it ("opencode
// restarted", or Debug-stale silence). This reader is the deadline's
// cross-boot sweep: it WARNs the typed reason instead. An arm that died
// with the process BEFORE its deadline keeps today's behavior (the M3
// trade-off stands pre-deadline).
//
// The core parameter is injected so tests can assert on emitted fields.
func logRestartReason(markerPath string, core zapcore.Core) {
	// Consume the NEWEST marker (primary or per-uid fallback) and sweep
	// any stale siblings from the other uid so they cannot re-surface
	// as stale attributions on later boots.
	resolved := markerPath
	if newest, ok := newestRestartMarker(restartMarkerCandidates(markerPath)); ok {
		resolved = newest
	}
	r, ok := readRestartReasonMarker(markerPath, core)
	if !ok {
		return
	}
	defer func() {
		for _, c := range restartMarkerCandidates(markerPath) {
			_ = os.Remove(c)
		}
		_ = os.Remove(resolved)
	}()

	// The armed-restart deadline's cross-boot sweep: an arm that never
	// resolved, past its TTL, is LOUD — never the misattributed
	// "opencode restarted" line, never Debug-stale silence.
	if r.Deadline != nil && r.Deadline.Outcome == "" {
		if armedAt, err := time.Parse(time.RFC3339, r.Deadline.ArmedAt); err != nil ||
			time.Since(armedAt) > time.Duration(r.Deadline.TtlSeconds)*time.Second {
			zap.New(core).Warn("armed restart never executed: the deadline passed without the restart firing (the armed-not-executed marker class)",
				zap.String("reason", r.Reason),
				zap.String("armedAt", r.Deadline.ArmedAt),
				zap.Int("ttlSeconds", r.Deadline.TtlSeconds),
				zap.String("policy", r.Deadline.Policy),
				zap.String("deadline", "expired"),
				zap.Strings("secretNames", r.SecretNames),
				zap.String("timestamp", r.Timestamp))
			return
		}
	}
	// The clear leg fired NO restart — the boot line must never claim
	// one ("opencode restarted" for a cleared arm is the misattribution
	// class this fix closes). Executed arms fall through to the restart
	// line below, truthfully.
	if r.Deadline != nil && r.Deadline.Outcome == RestartDeadlineOutcomeClearedOnDeadline {
		if isStaleRestartReason(r.Deadline.OutcomeAt) {
			zap.New(core).Debug("stale restart-reason marker from previous run (may be unrelated to this boot)")
			return
		}
		zap.New(core).Info("armed restart cleared at its deadline (operator policy — no restart was fired)",
			zap.String("reason", r.Reason),
			zap.String("outcome", r.Deadline.Outcome),
			zap.Strings("secretNames", r.SecretNames),
			zap.String("timestamp", r.Timestamp))
		return
	}

	// Freshness for a resolved arm keys off the OUTCOME (the restart's
	// execution time), not the arm time: an arm that rode a maintenance
	// window for hours and executed minutes before the pod died is a
	// FRESH attribution — the arm age is not the restart age.
	freshnessTS := r.Timestamp
	if r.Deadline != nil && r.Deadline.OutcomeAt != "" {
		if _, err := time.Parse(time.RFC3339, r.Deadline.OutcomeAt); err == nil {
			freshnessTS = r.Deadline.OutcomeAt
		}
	}

	logger := zap.New(core).With(
		zap.String("reason", r.Reason),
		zap.Strings("secretNames", r.SecretNames),
		zap.String("timestamp", r.Timestamp),
	)
	if isStaleRestartReason(freshnessTS) {
		logger.Debug("stale restart-reason marker from previous run (may be unrelated to this boot)")
		return
	}
	logger.Info("opencode restarted")
}

// isStaleRestartReason returns true if the marker timestamp is older than
// restartReasonStaleThreshold relative to now, or if the timestamp cannot
// be parsed. The safe fallback for an unparseable timestamp is stale
// (never misattribute a fresh restart to a marker with unknown age).
func isStaleRestartReason(timestamp string) bool {
	ts, err := time.Parse(time.RFC3339, timestamp)
	if err != nil {
		return true
	}
	return time.Since(ts) > restartReasonStaleThreshold
}

// classifySecretRestartReason maps a credential batch to the restart
// reason that should be recorded. api-key changes take precedence over
// env-secret changes (a mixed batch is recorded as api_key_changed).
// Returns ("", nil) when the batch contains no restart-triggering secret
// type, so callers can skip both the marker write and the restart.
//
// For env-secrets the env var name (Metadata["var_name"]) is preferred
// over the secret Name in SecretNames — the var name is what appears in
// opencode's environment and is the directly actionable identifier for an
// operator diagnosing the restart. The secret Name is used as a fallback
// when var_name is absent, and for api-key entries (which have no
// var_name).
func classifySecretRestartReason(batch []secrets.Secret) (reason string, secretNames []string) {
	hasAPIKey := false
	hasEnvSecret := false
	for _, s := range batch {
		switch s.Type {
		case "api-key":
			hasAPIKey = true
			secretNames = append(secretNames, s.Name)
		case "env-secret":
			hasEnvSecret = true
			if vn := s.Metadata["var_name"]; vn != "" {
				secretNames = append(secretNames, vn)
			} else {
				secretNames = append(secretNames, s.Name)
			}
		}
	}
	switch {
	case hasAPIKey:
		return "api_key_changed", secretNames
	case hasEnvSecret:
		return "env_secrets_changed", secretNames
	default:
		return "", nil
	}
}
