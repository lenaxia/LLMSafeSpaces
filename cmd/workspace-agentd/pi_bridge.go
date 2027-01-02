// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// pi_bridge.go — the harness-port HTTP surface (S5, the "agentd
// bridge" S4's transport contract names): supervise-pi serves
// agentd.AgentPort (4096 — the port opencode serve holds on opencode
// pods; on pi pods the bridge holds it) so the API server's pi
// Transport (pkg/agent/pi/podtransport.go) drives the in-pod RPC
// children exactly where the opencode adapter drives opencode serve.
//
// The bridge is a DUMB PIPE by contract: it authenticates (the same
// per-workspace Basic auth opencode serve used — username
// agentd.AuthUsername, password from the workspace password secret),
// routes, and streams; every byte of pi RPC wire knowledge (command
// names, response envelopes, event records) stays inside
// pkg/agent/pi (S4) and the S2 supervisor. No compatibility shims
// onto opencode's route shapes — a pi pod is honestly a pi pod.
//
// Surface (bridge v1, mirroring the S4 Transport interface 1:1):
//
//	GET    /v1/pi/sessions             ListSessionFiles
//	POST   /v1/pi/sessions/{id}        CreateSession  (spawn pinned child)
//	DELETE /v1/pi/sessions/{id}        RemoveSessionFile (unlink + release)
//	GET    /v1/pi/sessions/{id}/file   OpenSessionFile (raw JSONL)
//	POST   /v1/pi/sessions/{id}/rpc    Session Call    (attach + command)
//	POST   /v1/pi/sessions/{id}/release Release        (stop child, keep file — #2265 M1)
//	POST   /v1/pi/sessions/{id}/kill   KillSession     (kill child now, keep file — the stop escalation)
//	POST   /v1/pi/control/rpc          Control Call    (ephemeral --no-session child)
//	GET    /v1/pi/sessions/{id}/events Events          (SSE of raw records)
//	GET    /v1/pi/status               HarnessStatus   (live session→status map, #2174)
//
// SSE framing: one `data: <record>\n\n` per stdout record — the same
// one-line-per-record contract the JSONL pump sees; the API-side
// transport injects the session id the S4 contract requires.

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
)

// bridgeSessionIDRe is the bridge's id guard (S4's validateSessionID
// stance: pi's charset minus '.', so ids stay path-safe for every
// transport; mirrored here because cmd cannot import the unexported
// pkg/agent/pi validator — the shared constraint is pi's documented
// --session-id charset, cited in both files).
var bridgeSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// eventHub is the bridge's per-session raw-event fan-out: the
// aggregator tap publishes; SSE subscribers receive. Bounded channels
// (64 records): a slow consumer drops records rather than blocking
// the pump — an SSE replay gap surfaces to the client as a stream
// hiccup, never as a wedged harness.
type eventHub struct {
	mu   sync.Mutex
	subs map[string]map[chan []byte]struct{}
}

func newEventHub() *eventHub {
	return &eventHub{subs: make(map[string]map[chan []byte]struct{})}
}

func (h *eventHub) subscribe(sessionID string) (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	defer h.mu.Unlock()
	set, ok := h.subs[sessionID]
	if !ok {
		set = make(map[chan []byte]struct{})
		h.subs[sessionID] = set
	}
	set[ch] = struct{}{}
	cancel := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if set, ok := h.subs[sessionID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, sessionID)
			}
		}
	}
	return ch, cancel
}

func (h *eventHub) publish(sessionID string, raw []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[sessionID] {
		select {
		case ch <- raw:
		default: // slow consumer: drop, never block the pump
		}
	}
}

// piBridge serves bridge v1 from the supervise-pi process.
type piBridge struct {
	log        *zap.Logger
	sup        *piSupervisor
	sessionDir string
	hub        *eventHub
	password   string
	srv        *http.Server
	// dedupe is the #2257 session-message admission ledger: per
	// session recent-key LRU (generation-scoped — see
	// bridgeDedupeState), consulted ONLY on commands carrying the
	// optional dedupeKey field (pi_bridge_dedupe.go).
	dedupe map[string]*bridgeDedupeState
	// drained holds, per session, the dedupe keys whose messages an
	// abort's clear_queue took out of the child and that have not been
	// re-queued yet (pi_bridge_dedupe.go trackDrainAndRestore). It is
	// NOT generation-scoped: the drained copy lives in the caller, not
	// in the child.
	drained map[string][]bridgeDrainedKey
	mu      sync.Mutex
}

// newPiBridge constructs the bridge and installs the aggregator tap
// (the SSE fan-out's feed). The password is the workspace password
// (readBridgePasswordEnv — the same OPENCODE_SERVER_PASSWORD delivery
// the controller wires for both harnesses).
func newPiBridge(sup *piSupervisor, password string) *piBridge {
	b := &piBridge{
		log:        sup.log.With(zap.String("component", "pi_bridge")),
		sup:        sup,
		sessionDir: sup.cfg.SessionDir,
		hub:        newEventHub(),
		password:   password,
		dedupe:     map[string]*bridgeDedupeState{},
		drained:    map[string][]bridgeDrainedKey{},
	}
	sup.agg.setEventTap(func(sessionID string, raw []byte) {
		if sessionID != "" {
			b.hub.publish(sessionID, raw)
		}
	})
	return b
}

// handler builds the authenticated mux.
func (b *piBridge) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/pi/sessions", b.handleSessionList)
	mux.HandleFunc("/v1/pi/sessions/", b.handleSessionRoutes)
	mux.HandleFunc("/v1/pi/control/rpc", b.handleControlRPC)
	mux.HandleFunc("/v1/pi/status", b.handleStatus)
	return b.basicAuth(mux)
}

// basicAuth enforces the workspace password with the same Basic
// contract opencode serve enforced (username agentd.AuthUsername).
// Constant-time compare; no password configured (dev) fails CLOSED
// for remote requests — a bridge without a password never serves.
func (b *piBridge) basicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b.password == "" || b.password == "change-me" {
			http.Error(w, `{"error":"bridge password unconfigured"}`, http.StatusServiceUnavailable)
			return
		}
		user, pass, ok := r.BasicAuth()
		passOK := ok && user == agentd.AuthUsername &&
			subtleConstantTimeEq(pass, b.password)
		if !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="llmsafespaces"`)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func subtleConstantTimeEq(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// serve binds the harness port and serves until ln closes. Called on
// the supervisor's root context; shutdown tears the server down.
func (b *piBridge) serve(ln net.Listener) error {
	b.srv = &http.Server{Handler: b.handler(), ReadHeaderTimeout: 10 * time.Second}
	return b.srv.Serve(ln)
}

func (b *piBridge) close() {
	if b.srv != nil {
		_ = b.srv.Close()
	}
}

// --- handlers ------------------------------------------------------------

func (b *piBridge) handleSessionList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	ids, err := piScanSessionDir(b.sessionDir)
	if err != nil {
		http.Error(w, `{"error":"session dir scan failed"}`, http.StatusInternalServerError)
		return
	}
	type fileMeta struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		ModifiedAt string `json:"modifiedAt"`
		SizeBytes  int64  `json:"sizeBytes"`
	}
	out := make([]fileMeta, 0, len(ids))
	for _, id := range ids {
		path, err := piSessionPath(b.sessionDir, id)
		if err != nil {
			continue
		}
		info, err := os.Stat(path) //nolint:gosec // within the session dir
		if err != nil {
			continue
		}
		out = append(out, fileMeta{
			ID: id, Name: filepath.Base(path),
			ModifiedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
			SizeBytes:  info.Size(),
		})
	}
	writeJSONBridge(w, http.StatusOK, map[string]any{"sessions": out})
}

// handleSessionRoutes dispatches /v1/pi/sessions/{id}[/{rpc,file,events}].
func (b *piBridge) handleSessionRoutes(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/v1/pi/sessions/")
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, `{"error":"session id required"}`, http.StatusBadRequest)
		return
	}
	id := parts[0]
	if !bridgeSessionIDRe.MatchString(id) {
		http.Error(w, `{"error":"invalid session id charset"}`, http.StatusBadRequest)
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		b.handleSessionCreate(w, r, id)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		b.handleSessionRemove(w, r, id)
	case len(parts) == 2 && parts[1] == "rpc" && r.Method == http.MethodPost:
		b.handleSessionRPC(w, r, id)
	case len(parts) == 2 && parts[1] == "file" && r.Method == http.MethodGet:
		b.handleSessionFile(w, r, id)
	case len(parts) == 2 && parts[1] == "events" && r.Method == http.MethodGet:
		b.handleSessionEvents(w, r, id)
	case len(parts) == 2 && parts[1] == "release" && r.Method == http.MethodPost:
		b.handleSessionRelease(w, r, id)
	case len(parts) == 2 && parts[1] == "kill" && r.Method == http.MethodPost:
		b.handleSessionKill(w, r, id)
	default:
		http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
	}
}

// handleSessionCreate spawns the session's pinned child (attach
// semantics: an existing id resumes its persisted session — the S4
// CreateSession contract is spawn-with-id, identical here).
func (b *piBridge) handleSessionCreate(w http.ResponseWriter, r *http.Request, id string) {
	b.sup.agg.Revive(id)
	if _, err := b.sup.policy.Attach(r.Context(), id); err != nil {
		writeJSONBridge(w, attachErrorStatus(err), map[string]any{"error": err.Error()})
		return
	}
	writeJSONBridge(w, http.StatusCreated, map[string]any{"ok": true, "sessionID": id})
}

// attachErrorStatus maps policy attach failures to HTTP verdicts: the
// fleet-cap refusal is retryable saturation (429 — the caller backs off
// and retries when a child frees; the C1 cap is the incident's missing
// bound), everything else is the honest 502.
func attachErrorStatus(err error) int {
	if errors.Is(err, ErrPiFleetCapReached) {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}

// handleSessionRemove releases the live child and unlinks EVERY
// persisted file for the session ("Sessions can be removed by deleting
// their .jsonl files", session-format.md — the S4 RemoveSessionFile
// contract). Release runs FIRST and unconditionally: a fresh session
// whose child has not flushed its first file yet must still be
// stopped, or the child writes the file afterwards and the deleted
// session reappears. Every <ts>_<id>.jsonl match is unlinked (the dir
// scan keeps an id listed while ANY of its files remains), and ok is
// answered only when the dir read succeeded and no match remains — a
// dir read failure (EACCES/EIO) is a 500, never "already gone".
func (b *piBridge) handleSessionRemove(w http.ResponseWriter, r *http.Request, id string) {
	b.sup.policy.Release(id)
	if err := piRemoveSessionFiles(b.sessionDir, id); err != nil {
		writeJSONBridge(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	b.sup.agg.Forget(id)
	writeJSONBridge(w, http.StatusOK, map[string]any{"ok": true, "sessionID": id})
}

// piReadCommands are the session commands that only read state. Sent to
// an id the bridge knows nothing about, they would spawn a fresh child
// that answers an empty idle session.
var piReadCommands = map[string]bool{
	"get_state":         true,
	"get_session_stats": true,
	"get_entries":       true,
}

// sessionAbsent reports the definitive not-found for a session command
// (tsk-remote-marigold-triumphs). Attach spawns a child for any id, and
// a child started for a deleted or never-created id answers get_state
// as an empty idle session, so GetSession and every snapshot built on
// it reported a deleted session as alive and idle. The verdict:
//
//   - a deleted id (Forget, not re-created since) with no persisted
//     file is gone for every command;
//   - a read command for an id with no persisted file and no cell (no
//     child attached, not listed by the dir scan) is gone: the session
//     never existed here.
//
// Write commands for an unknown id keep attaching (spawn-with-id is how
// a session created before a bridge restart gets its first turn). A dir
// read failure is not a verdict: the command goes through.
func (b *piBridge) sessionAbsent(id, command string) bool {
	deleted := b.sup.agg.Deleted(id)
	if !deleted && (!piReadCommands[command] || b.sup.agg.Known(id)) {
		return false
	}
	files, err := piSessionFiles(b.sessionDir, id)
	if err != nil {
		return false
	}
	return len(files) == 0
}

// writeSessionNotFound answers the definitive not-found in the phrasing
// the API-side transport types as agent.ErrSessionNotFound.
func writeSessionNotFound(w http.ResponseWriter, id string) {
	writeJSONBridge(w, http.StatusNotFound, map[string]any{"error": "session not found: " + id})
}

// handleSessionRelease stops the session's live child and KEEPS the
// persisted .jsonl (#2265 M1, design 0076 §3.5 — the auto-archive's
// pod-side leg). Unlike handleSessionRemove (DELETE: unlink + release),
// NOTHING is deleted: the transcript survives, history stays viewable
// (the #1627 reversible contract), and attach-on-demand re-spawns the
// child if the platform ever unarchives the session. The stop itself
// is the rpc.md graceful ladder (stdin EOF — an in-flight turn
// completes — then bounded grace, SIGTERM, SIGKILL), owned by the
// per-session policy's Release. Idempotent: an unknown or already-
// stopped session succeeds (the desired end state holds).
func (b *piBridge) handleSessionRelease(w http.ResponseWriter, r *http.Request, id string) {
	b.sup.policy.Release(id)
	writeJSONBridge(w, http.StatusOK, map[string]any{"ok": true, "sessionID": id})
}

// handleSessionKill kills the session's live child at once and keeps
// the persisted .jsonl (the stop escalation, pi_kill.go): the Stop
// whose cooperative abort the child never answered, and the forced
// stop. Unlike release there is no graceful rung — pi's stdin-EOF
// shutdown waits for the very turn being stopped. Idempotent: a
// session with no live child answers killed=false.
func (b *piBridge) handleSessionKill(w http.ResponseWriter, _ *http.Request, id string) {
	k, ok := b.sup.policy.(piChildKiller)
	if !ok {
		writeJSONBridge(w, http.StatusNotImplemented, map[string]any{"error": "this pi process policy cannot kill a session's child"})
		return
	}
	killed := k.Kill(id)
	b.log.Warn("pi bridge: session child killed (stop escalation)",
		zap.String("session", id), zap.Bool("was_running", killed))
	writeJSONBridge(w, http.StatusOK, map[string]any{"ok": true, "sessionID": id, "killed": killed})
}

// handleSessionRPC issues one id-correlated command against the
// session's child and writes the child's response record VERBATIM —
// the complete response envelope ({"type":"response","id","command",
// "success","data"}). The S4 dumb-pipe contract: the API-side
// transport (pkg/agent/pi transport.go piCallResult) decodes the
// envelope — verdict and error text cross intact, and the bridge
// never inspects the body (2026-12-05 incident: the bridge wrote only
// the envelope's data member, every command decoded as
// success:false, and every pi session create failed with
// "unknown error").
//
// ONE declared inspection exception (#2257, design 0076 §7.1): the
// optional top-level "dedupeKey" string — the session-message
// admission's client dedup key. A command whose key this session has
// already admitted no-ops: 200 with the synthetic "handled"
// disposition envelope (a complete envelope — the incident's other
// half), the child never sees it. Commands without the field take
// the verbatim path byte-identically.
//
// The 2026-12-13 duplicate-delivery fix made two changes to the key's
// lifetime, both in the service of "one send → one transcript entry":
//
//   - ATTACH FIRST, admit second: the ledger is GENERATION-scoped
//     (bridgeDedupeState) and the generation is only knowable from
//     the live handle, so the admission consults the ledger against
//     the attached child's epoch. A crash/respawn, an idle-child
//     release, or any other generation bump resets the session's
//     ledger — a re-drive re-prompts, because the queued prompt the
//     retained key keyed died with the old generation (at-least-once;
//     never a stale-key silent drop).
//   - A forward whose bytes were WRITTEN but whose response never
//     arrived (piResponseLostError — the ctx deadline or the caller
//     cancel landing after the write) KEEPS the key: the child
//     already holds the command (pi queues RPC responses behind
//     in-flight agent work), so the retry no-ops instead of
//     re-prompting — the exact at-most-once-per-key contract the
//     #2257 comment below always declared but the unconditional
//     un-admit never implemented. Every never-written class (attach
//     failure, encode, write failure, child exit) un-admits exactly
//     as before: a first delivery that never reached the child must
//     never poison the key for the TTL.
func (b *piBridge) handleSessionRPC(w http.ResponseWriter, r *http.Request, id string) {
	var cmd map[string]any
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&cmd); err != nil {
		http.Error(w, `{"error":"command body must be one JSON object"}`, http.StatusBadRequest)
		return
	}
	if b.sessionAbsent(id, commandTypeOf(cmd)) {
		writeSessionNotFound(w, id)
		return
	}
	key := bridgeDedupeKeyOf(cmd)
	// Attach before the admission consult: on an attach failure
	// nothing has reached the child, no key is admitted, and the 502
	// is the honest retryable verdict (the #2257 at-least-once leg).
	handle, err := b.sup.policy.Attach(r.Context(), id)
	if err != nil {
		writeJSONBridge(w, attachErrorStatus(err), map[string]any{"error": err.Error()})
		return
	}
	if key == "" && commandTypeOf(cmd) == "follow_up" && b.swallowRepromptedRequeue(id, bridgeMessageOf(cmd)) {
		// A late re-queue of a drained message the delivery ledger
		// already re-prompted: answer as queued, do not queue it twice.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"type":"response","command":"follow_up","success":true,"data":{"disposition":"queued","restored":"redrive"}}`))
		return
	}
	if b.claimDrainedForReprompt(id, handle.Generation(), key) {
		b.log.Info("pi bridge: re-prompting a drained message that was not re-queued (pause-mode abort or failed restore)",
			zap.String("session", id), zap.String("dedupeKey", key))
	}
	if b.drainedAwaitingRequeue(id, key) {
		// The abort's drained copy is on its way back as a re-queue. When
		// the child restarted after the drain, the new generation's ledger
		// does not hold the key yet, and forwarding would queue the
		// message twice.
		pkgOpsMetrics.RecordMessageDedupeNoop(workspaceIDFromEnv())
		b.log.Info("pi bridge: dedupe no-op — the key was drained by an abort and its re-queue is pending",
			zap.String("session", id),
			zap.String("dedupeKey", key),
			zap.Uint64("generation", handle.Generation()))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(dedupeNoopResponse(commandTypeOf(cmd), "queued"))
		return
	}
	if key != "" {
		if !b.dedupeLedgerFor(id, handle.Generation()).admitText(key, bridgeMessageOf(cmd)) {
			pkgOpsMetrics.RecordMessageDedupeNoop(workspaceIDFromEnv())
			b.log.Info("pi bridge: dedupe no-op — a repeat of an already-forwarded key (the at-most-once-per-key contract)",
				zap.String("session", id),
				zap.String("dedupeKey", key),
				zap.Uint64("generation", handle.Generation()))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(dedupeNoopResponse(commandTypeOf(cmd), b.dedupeLedgerFor(id, handle.Generation()).dispositionOf(key)))
			return
		}
	}
	// The admit above is provisional until the command is FORWARDED —
	// with ONE 2026-12-13 carve-out: a response-lost forward (the
	// bytes written, the ack unknown — piResponseLostError) KEEPS the
	// key (the child already holds the command; the retry no-ops).
	// Every never-written class un-admits (a failed first delivery
	// must not poison the key for the TTL — the worker's legitimate
	// retry re-admits and reaches the child; a LOST wake acked
	// delivered is the exact #2257 anti-pattern).
	resp, err := handle.CallRaw(r.Context(), cmd)
	if err != nil {
		if key != "" && !isPiResponseLost(err) {
			b.dedupeLedgerFor(id, handle.Generation()).unadmit(key)
		}
		writeJSONBridge(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	refused := piResponseRefused(resp)
	if key != "" && refused {
		// pi answered and REFUSED the command (success:false — e.g.
		// "Cannot submit a prompt while compaction is in progress"): the
		// child does not hold it. Keeping the key would turn every
		// re-drive into a deduped no-op for a message pi never took
		// (tsk-level-seasoning-seizes).
		b.dedupeLedgerFor(id, handle.Generation()).unadmit(key)
	}
	if !refused {
		if key != "" {
			b.dedupeLedgerFor(id, handle.Generation()).setDisposition(key, piResponseDisposition(resp))
		}
		b.trackDrainAndRestore(id, handle.Generation(), key, cmd, resp)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	// #nosec G705 -- response body is the child's JSON RPC reply under
	// an explicit application/json Content-Type; the bridge is not an
	// HTML surface (basic-auth'd, consumed by the API server).
	_, _ = w.Write(resp)
}

// handleControlRPC issues one sessionless command against an
// ephemeral --no-session child (the S4 Control contract). Spawn-per-
// request is the recorded S5 cost posture: control commands are rare
// (model catalog), an ephemeral child never pollutes the session dir
// or the aggregator (no session id, no tap), and S7's validation epic
// measures whether a pooled control child is warranted.
func (b *piBridge) handleControlRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	var cmd map[string]any
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&cmd); err != nil {
		http.Error(w, `{"error":"command body must be one JSON object"}`, http.StatusBadRequest)
		return
	}
	cfg := b.sup.cfg
	cfg.SessionID = ""
	cfg.Ephemeral = true
	child := newPiChild(cfg, b.log, nil)
	if err := child.start(); err != nil {
		writeJSONBridge(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("control child spawn: %v", err)})
		return
	}
	// The shutdown ladder's detached lifetime is the POINT: it must run
	// to completion even when the caller has vanished (the linter does
	// not credit context.WithoutCancel as request-derived).
	defer func() { //nolint:contextcheck // detached-by-design; see comment above
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		defer cancel()
		_ = child.Shutdown(ctx, 2*time.Second, time.Second)
	}()
	resp, err := child.CallRaw(r.Context(), cmd)
	if err != nil {
		writeJSONBridge(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(resp)
}

// handleStatus serves the supervisor's LIVE harness-status snapshot
// projected to the session→status map (#2174, parent #2164 scope 6):
// the API-side status checker (pkg/agent/pi StatusClient) reads here
// because the control socket (127.0.0.1:4099, the harness_status
// method's own surface) is unreachable from the API server, and the
// design-0055 busy authority on pi IS the supervisor's aggregator.
// One live HarnessStatus() per read — no caching, no per-session
// get_state fan-out (a busy child queues RPC behind in-flight work and
// could never report the busy state a drain waits on). Behind the
// bridge's existing constant-time workspace-password Basic gate.
func (b *piBridge) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method not allowed"}`, http.StatusMethodNotAllowed)
		return
	}
	snap := b.sup.HarnessStatus()
	sessions := make(map[string]string, len(snap.Sessions))
	for _, s := range snap.Sessions {
		sessions[s.ID] = s.Status
	}
	writeJSONBridge(w, http.StatusOK, map[string]any{
		"harness":        "pi",
		"sessions":       sessions,
		"sessionsActive": snap.SessionsActive,
		// The child fleet line (pi_reap.go): live children vs the
		// declared budget — the operator's fleet-size truth on the same
		// surface the API status checker already reads.
		"childrenLive": snap.ChildrenLive,
		"childCap":     snap.ChildCap,
	})
}

// handleSessionFile streams the persisted JSONL (the VerifyDelivery /
// CountMessages / title-scan path — works while no child lives).
func (b *piBridge) handleSessionFile(w http.ResponseWriter, r *http.Request, id string) {
	path, err := piSessionPath(b.sessionDir, id)
	if err != nil {
		http.Error(w, `{"error":"session file not found"}`, http.StatusNotFound)
		return
	}
	f, err := os.Open(path) //nolint:gosec // within the session dir
	if err != nil {
		http.Error(w, `{"error":"session file unreadable"}`, http.StatusInternalServerError)
		return
	}
	defer func() { _ = f.Close() }()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintln(w, "") // header flush before the body copy
	buf := make([]byte, 32*1024)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// handleSessionEvents streams the session's live records over SSE.
// Subscribing before prompting is the documented order (rpc.md) —
// the endpoint subscribes FIRST, then attaches the child so replay
// from zero is impossible by construction for records emitted after
// the subscribe. `?attach=0` (#2165) skips the attach: the pod-side
// event pump subscribes this way — a per-session child exists only
// while a turn runs (the admission path's own attach), so a pump that
// attached proactively would hold one ~79 MiB child per persisted
// session row just to receive records that only exist mid-turn.
// API-side consumers (the podtransport path) keep the attaching
// default unchanged — the default attach is BOUNDED by the idle-child
// reap sweep (pi_reap.go): a child this subscribe spawns that no
// active turn needs is released after the never-prompted grace, and
// the archived-set release (pi_fleet_release.go) retires archived
// sessions' children while this stream stays open for reads (the
// #1627 reversible contract: the hub fans out from the aggregator,
// which needs no child).
func (b *piBridge) handleSessionEvents(w http.ResponseWriter, r *http.Request, id string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, `{"error":"streaming unsupported"}`, http.StatusInternalServerError)
		return
	}
	if b.sessionAbsent(id, "") {
		writeSessionNotFound(w, id)
		return
	}
	ch, cancel := b.hub.subscribe(id)
	defer cancel()
	// Attach so a session nobody prompted yet has a live child to
	// prompt; an attach failure for a persisted session still streams
	// (the next attach attempt rides the rpc endpoint).
	if r.URL.Query().Get("attach") != "0" {
		if _, err := b.sup.policy.Attach(r.Context(), id); err != nil {
			b.log.Debug("pi bridge: events attach failed; streaming anyway",
				zap.String("session", id), zap.Error(err))
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, ": subscribed %s\n\n", id) // #nosec G705 -- SSE comment under text/event-stream; not HTML
	flusher.Flush()
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case raw := <-ch:
			// #nosec G705 -- SSE records under an explicit
			// text/event-stream Content-Type (set above); not an HTML
			// surface — the consumer is the API server's pi transport.
			_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func writeJSONBridge(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}
