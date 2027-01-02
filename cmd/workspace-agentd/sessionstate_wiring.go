// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// Epic 69 US-69.2: construction + wiring of the sessionstate authority.
// The authority itself (cmd/workspace-agentd/sessionstate) is dialect-free
// machinery; the opencode implementations of its two seams live here in the
// wiring layer, consistent with agentd's existing dialect handling (the
// tracker). US-69.3 relocates full contract translation behind the adapter
// seam and grows these implementations.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/lenaxia/llmsafespaces/cmd/workspace-agentd/sessionstate"
	abiv1 "github.com/lenaxia/llmsafespaces/pkg/abi/v1"
	"github.com/lenaxia/llmsafespaces/pkg/agent"
	opencode "github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
	agentd "github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
	"github.com/lenaxia/llmsafespaces/pkg/version"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// opencodeStoreReader is the US-69.3 StoreReader: opencode's session list
// is the store truth for statuses; the /question + /permission lists are
// the truth for pending inputs. Respects ctx; a wedged opencode surfaces as
// ctx deadline (M3.1).
type opencodeStoreReader struct {
	client *OpenCodeClient
}

// probeServerGeneration is the ONE bounded /api/info read behind the
// boot refusal (server_generation.go): 200-JSON carrying a version string ⇒ 2.x (definitive); any other
// non-5xx HTTP answer (the 1.18.x HTML catch-all, a 404, a versionless
// body) ⇒ V1 EVIDENCE (definitive for this read only — callers confirm
// it over time and re-verify); a 5xx (the harness boot window) or a
// transport failure ⇒ indefinite.
func probeServerGeneration(ctx context.Context, client *OpenCodeClient) (v2, definitive bool) {
	if client == nil {
		return false, false
	}
	// The caller's ctx bounds the probe; the 2s ceiling caps it
	// regardless (a caller with a longer deadline must not hang the
	// ask-surface read on one probe).
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := client.doRequest(ctx, "/api/info")
	if err != nil {
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusInternalServerError {
		// A 5xx is the harness's own boot window (opencode answers 503
		// while its routes come up) — never a generation verdict. The
		// 2026-12-27 e845e1d1 incident: a boot-window answer latched a
		// 2.5.1 server V1 for the process lifetime (every arm then read
		// the HTML shell; no ask ever registered).
		return false, false
	}
	if resp.StatusCode != http.StatusOK {
		return false, true // a real answer that is not the 2.x info route
	}
	var info struct {
		Version string `json:"version"`
	}
	if derr := decodeStrict(io.LimitReader(resp.Body, 4096), &info); derr != nil || info.Version == "" {
		return false, true // 200 non-JSON (the HTML shell) or versionless: 1.x
	}
	return true, true
}

// liveRegistryBudget bounds the registry fetch inside the store read:
// the evidence read runs under the reconcile pass's own deadline, and
// the registry is one more synchronous harness call (#1722's settle
// gate input).
var liveRegistryBudget = 2 * time.Second

func (r opencodeStoreReader) SessionStates(ctx context.Context) (map[string]sessionstate.SessionSeed, error) {
	sessions, err := r.client.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	// #1722's settle gate: the harness's LIVE turn registry. The list
	// status above is idle-biased (records survive the turn), so the
	// evidence busy-clear needs the live view to distinguish "turn
	// observably finished" from "silent long turn". Wire-proven on
	// 1.18.15: busy throughout a tool execution, cleared by the abort.
	// CONSERVATIVE on failure: a registry that cannot be read marks
	// every session potentially-live (LiveBusy=true) — the settle
	// retries on the next pass (15s), never mis-fires mid-turn.
	registry, regErr := func() (map[string]string, error) {
		regCtx, cancel := context.WithTimeout(ctx, liveRegistryBudget)
		defer cancel()
		return r.fetchLiveTurnRegistry(regCtx)
	}()
	liveUnknown := regErr != nil
	out := make(map[string]sessionstate.SessionSeed, len(sessions))
	for _, s := range sessions {
		var status abiv1.SessionStatus
		switch s.Status {
		case "busy":
			status = abiv1.SessionStatus_SESSION_STATUS_BUSY
		case "error":
			status = abiv1.SessionStatus_SESSION_STATUS_ERROR
		default:
			status = abiv1.SessionStatus_SESSION_STATUS_IDLE
		}
		// The live-turn verdict reads the lane-6 table
		// (session_status_vocab.go) — the ONE raw-status vocabulary the
		// statusz floor and MCP busy judge by (D9).
		// #2495: the list's title rides the seed — the read it already
		// performed and dropped (the pi's ListSessions title assignment
		// mirrored at the sync's seam; the title-less record shape's fix).
		out[s.ID] = sessionstate.SessionSeed{
			Status:   status,
			Title:    s.Title,
			LiveBusy: liveUnknown || sessionStatusSaysBusy(registry[s.ID]),
		}
	}
	questions, qerr := r.fetchQuestionList(ctx)
	if qerr != nil {
		return nil, qerr
	}
	for _, in := range questions {
		if seed, ok := out[in.SessionID]; ok {
			seed.PendingInputs = append(seed.PendingInputs, questionToABI(in))
			out[in.SessionID] = seed
		}
	}
	permissions, perr := r.fetchPermissionList(ctx)
	if perr != nil {
		return nil, perr
	}
	for _, in := range permissions {
		if seed, ok := out[in.SessionID]; ok {
			seed.PendingInputs = append(seed.PendingInputs, permissionToABI(in))
			out[in.SessionID] = seed
		}
	}
	return out, nil
}

// fetchLiveTurnRegistry reads the live-turn registry (#2238): the
// presence-only GET /api/session/active (GetSessionActiveMap: presence
// renders as "busy" — the lane-6 live-turn word — and absence = idle).
// An unreadable registry stays the conservative liveUnknown=true
// posture (the settle retries on the next 15s pass, never mis-fires
// mid-turn).
func (r opencodeStoreReader) fetchLiveTurnRegistry(ctx context.Context) (map[string]string, error) {
	return r.client.GetSessionActiveMap(ctx)
}

// fetchQuestionList gathers the pending QUESTION asks — the global
// /api/form list behind the {data} envelope with DialectV2's form
// parser. The LENIENT pending-inputs posture (fetchList):
// unreachable/unimplemented routes are an authoritative empty; a
// corrupted 200 is not.
func (r opencodeStoreReader) fetchQuestionList(ctx context.Context) ([]*agent.QuestionRequest, error) {
	return fetchList(ctx, r.client, (&opencode.DialectV2{}).FormListPath(), (&opencode.DialectV2{}).ParseQuestionListItem)
}

// fetchPermissionList is fetchQuestionList's permission twin
// (/api/permission/request).
func (r opencodeStoreReader) fetchPermissionList(ctx context.Context) ([]*agent.PermissionRequest, error) {
	return fetchList(ctx, r.client, (&opencode.DialectV2{}).PermissionListPath(), (&opencode.DialectV2{}).ParsePermissionListItem)
}

// messageEvidenceItem is one message row in the evidence walk's
// shape: the store id, the item's kind word (the top-level type —
// "assistant", "user", …), the part type words (the assistant item's
// content[]), and the assistant row's turn-finish value (the top-level
// finish — the #1732 discriminator:
// "stop" the clean end, "unknown" the interrupted generation, "" the
// row that never completed; empty on non-assistant rows). Both evidence
// readers (the presence recount and the promotion-presence membership
// scan) walk pages of these; the #2420 boot replay's settled-tail guard
// reads the finish (#2420 item 6, the r1 review's correctness finding).
type messageEvidenceItem struct {
	ID     string
	Kind   string
	Parts  []string
	Finish string
}

// fetchMessageEvidencePage reads ONE page of a session's message
// history: GET /api/session/{id}/message?limit=N[&cursor=<opaque>] —
// the {data:[items], cursor:{next}} envelope, the typed union rows
// (top-level id + type + finish; the assistant items' content[] parts),
// the next cursor from the BODY. The path rides DialectV2's
// SessionMessagePath (never a hand-rolled literal). A null/absent
// cursor.next is the exhaustion verdict ("" — absence proven / count
// complete).
//
// The failure philosophy is the leg-10 discipline: a transport
// failure, a non-2xx status, or a corrupted 200 body is an ERROR
// (indeterminate — never a phantom absence/low count), and the decode
// is strict with an 8 MiB page bound.
func (r opencodeStoreReader) fetchMessageEvidencePage(ctx context.Context, sessionID, cursor string) ([]messageEvidenceItem, string, error) {
	path := (&opencode.DialectV2{}).SessionMessagePath(sessionID) + "?limit=" + strconv.Itoa(messageEvidencePageSize)
	if cursor != "" {
		path += "&cursor=" + cursor
	}
	resp, err := r.client.doRequest(ctx, path)
	if err != nil {
		return nil, "", fmt.Errorf("message evidence GET %s: %w", path, err)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, "", fmt.Errorf("message evidence GET %s: status %d", path, resp.StatusCode)
	}
	var page struct {
		Data []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
			Finish string `json:"finish"`
		} `json:"data"`
		Cursor struct {
			Next string `json:"next"`
		} `json:"cursor"`
	}
	decodeErr := decodeStrict(io.LimitReader(resp.Body, 8<<20), &page)
	_ = resp.Body.Close()
	if decodeErr != nil {
		return nil, "", fmt.Errorf("message evidence GET %s: decode: %w", path, decodeErr)
	}
	items := make([]messageEvidenceItem, 0, len(page.Data))
	for _, m := range page.Data {
		it := messageEvidenceItem{ID: m.ID, Kind: m.Type, Finish: m.Finish}
		for _, p := range m.Content {
			it.Parts = append(it.Parts, p.Type)
		}
		items = append(items, it)
	}
	return items, page.Cursor.Next, nil
}

// fetchList GETs a JSON-array endpoint and maps each entry through parse.
// Unreachable/unimplemented endpoints (404, conn refused) are an
// authoritative-empty for PENDING INPUTS specifically — opencode versions
// without the endpoints never had questions; session-list errors above are
// the real store-read failure path. A 200 carrying a corrupted body is NOT
// that case: it is indeterminate (leg-10 wire drift) and errors — never a
// phantom-empty pending-inputs verdict. The list body is the {data}
// envelope (opencode.ParseAskListV2).
func fetchList[T any](ctx context.Context, client *OpenCodeClient, path string, parse func(json.RawMessage) (T, error)) ([]T, error) {
	resp, err := client.doRequest(ctx, path)
	if err != nil || resp.StatusCode >= 400 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return nil, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if rerr != nil {
		return nil, fmt.Errorf("gather %s: read: %w", path, rerr)
	}
	items, uerr := opencode.ParseAskListV2(raw)
	if uerr != nil {
		return nil, fmt.Errorf("gather %s: malformed body: %w", path, uerr)
	}
	var out []T
	for _, item := range items {
		v, err := parse(item)
		if err != nil {
			// Item-level drift is indeterminate, never absence —
			// same philosophy as fetchListStrict.
			return nil, fmt.Errorf("gather %s: item drift: %w", path, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// Message-evidence paging bounds (#1311): the list is newest-first with
// cursor pagination. 50/page × 40 pages = 2000 messages — a stranded
// admitted row's assistant message is recent in practice; a row deeper than
// the budget yields "no evidence" (error), never a false absence.
const (
	messageEvidencePageSize   = 50
	messageEvidencePageBudget = 40
)

// MessagePresence answers which of the given message IDs the harness store
// currently holds for a session — the #1311 reconcile pass's promotion
// evidence. Absence is only proven when the cursor exhausts (the
// verifydelivery rule); a page-budget overrun or transport error returns
// an error, which the sweep treats as NO evidence (rows untouched or
// status-evidence-only), never as absent.
func (r opencodeStoreReader) MessagePresence(ctx context.Context, sessionID string, messageIDs []string) (map[string]bool, error) {
	present := make(map[string]bool, len(messageIDs))
	if len(messageIDs) == 0 {
		return present, nil
	}
	want := make(map[string]struct{}, len(messageIDs))
	for _, id := range messageIDs {
		want[id] = struct{}{}
	}
	// Pre-seed every queried ID as absent so the returned map is
	// self-describing (each queried ID present with its verdict).
	for _, id := range messageIDs {
		present[id] = false
	}
	cursor := ""
	found := 0
	for page := 0; page < messageEvidencePageBudget; page++ {
		items, next, ferr := r.fetchMessageEvidencePage(ctx, sessionID, cursor)
		if ferr != nil {
			return nil, ferr
		}
		for _, m := range items {
			if _, ok := want[m.ID]; ok && !present[m.ID] {
				present[m.ID] = true
				found++
			}
		}
		if found == len(want) {
			return present, nil
		}
		if next == "" {
			return present, nil // history exhausted — absence proven
		}
		cursor = next
	}
	return nil, fmt.Errorf("message evidence page budget exhausted for session %s — absence unproven", sessionID)
}

func questionToABI(q *agent.QuestionRequest) *abiv1.InputRequest {
	in := &abiv1.InputRequest{Id: q.ID, SessionId: q.SessionID, Kind: abiv1.InputKind_INPUT_KIND_QUESTION}
	if len(q.Questions) > 0 {
		inq := q.Questions[0]
		in.Question = inq.Question
		in.Header = inq.Header
		in.Multiple = inq.Multiple
		in.Custom = inq.Custom
		for _, o := range inq.Options {
			in.Options = append(in.Options, &abiv1.InputOption{Label: o.Label, Description: o.Description})
		}
	}
	if q.Tool != nil {
		in.Tool = &abiv1.ToolRef{MessageId: q.Tool.MessageID, CallId: q.Tool.CallID}
	}
	return in
}

func permissionToABI(p *agent.PermissionRequest) *abiv1.InputRequest {
	in := &abiv1.InputRequest{
		Id: p.ID, SessionId: p.SessionID, Kind: abiv1.InputKind_INPUT_KIND_PERMISSION,
		Permission: p.Permission, Patterns: p.Patterns, Always: p.Always,
	}
	if p.Tool != nil {
		in.Tool = &abiv1.ToolRef{MessageId: p.Tool.MessageID, CallId: p.Tool.CallID}
	}
	return in
}

// platformDirFromEnv resolves the platform/ PVC subPath mount (US-69.2).
func platformDirFromEnv() string {
	if v := os.Getenv("LLMSAFESPACES_PLATFORM_DIR"); v != "" {
		return v
	}
	return sessionstate.DefaultPlatformDir
}

// newStateAuthority builds the authority and returns it plus the raw-event
// hook for the SSE tracker. S1 shadow semantics: a missing/unwritable
// platform dir (staged rollout, chart not yet carrying the subPath) degrades
// to an in-memory cursor with a loud WARN — the surface must be additive
// and harmless (design 0055 M4). At S2 the authority flag makes the durable
// cursor a boot requirement instead.
func newStateAuthority(client *OpenCodeClient, password, controlPlanePassword string) *sessionstate.Authority {
	var authority *sessionstate.Authority
	actor, supportedActions := opencodeActionSurface(client, password)
	cfg := sessionstate.Config{
		PlatformDir:  platformDirFromEnv(),
		Parser:       &opencode.ABITranslator{},
		Store:        opencodeStoreReader{client: client},
		Admitter:     opencodeAdmitter{password: password, client: client},
		Actor:        actor,
		Capabilities: bootCapabilityReport(client, supportedActions),
		// Design 0081 §3C: agentd's own evidence for a lost ask (the
		// asking tool part COMPLETED = answered, its resolution event
		// missed; running or errored = lost to the restart — the zombie
		// sweep settles orphaned parts to error, so error is never read
		// as "answered"), and the resume seam that carries a recovered
		// ask's answer.
		AskToolFinished: askToolFinishedFrom(client),
		AnswerResumer:   client.ResumeTurn,
		// US-69.12 stall wake (I6 wake-only recovery): a store refresh is
		// the nudge — events completing the stalled row's turn promote or
		// turn-end it; a still-missing promotion escalates via the
		// stalled-entries/wake-failure alerts. (A harness-specific
		// queue-poke lands only if a pinned version exposes one — the
		// probe discipline, never an invented route.)
		Wake: func(ctx context.Context, sessionID string) error {
			if authority == nil {
				return nil
			}
			log.Info("sessionstate: stall wake — reseeding from the store", zap.String("session", sessionID))
			return authority.Reseed(ctx, sessionstate.ReseedReasonStallWake)
		},
		// D6.1 pair: accept either credential across mixed-generation
		// windows; empty entries are skipped by the auth gate.
		Passwords: []string{controlPlanePassword, password},
		Logger:    log,
		// F3: the Deliver path registers the delivery-addressed session
		// in the projection's set (the same join the pi leg wires — a
		// session the projection has never seen must answer GetSnapshot
		// from the delivery ack onward).
		RegisterDeliverySession: func(sessionID string) {
			if authority == nil {
				return
			}
			authority.RegisterDeliverySession(sessionID)
		},
		// #1817/#1821 piece 1: contract frames leave keyed by the
		// phrase (harness id additive) — the frontend fold's join.
		IDTranslator: emissionIDTranslator,
		// #2061/#2064 story 1: the board turn-end probe seam — the
		// emitter answers claim-holder + advance at the harness's own
		// settle fold (applyHarnessEventLocked). Nil would mean the
		// feature is unwired (degraded); this wiring IS the opencode
		// leg's probe backend (board_turn_ledger.go).
		BoardTurnEndProbe: boardTurnEmitterInst().facts,
		// The empty-turn circuit breaker's opencode leg (2026-12-13):
		// the authority's turn-end fold feeds every turn's parts count
		// + last provider error into the shared breaker.
		GenerationBreaker: generationBreakerInst().observeAssistantTurn,
		// #2100 transport v2: ungated emission (the flag's kill-switch
		// is LLMSAFESPACES_BOARD_PRESENCEV2, the same env the engine
		// half reads; default ON — the class-kill is the fix).
		BoardTurnEndUngated: boardTransportV2Enabled(),
		// #2127: the deny bound's worker scope — BOARD WORKERS ONLY (the
		// spawner-minted registry; user chats keep their asks for the
		// human for as long as the human takes). The bound itself
		// resolves once at the authority construction entry (#2191 —
		// sessionstate.New, the single site both harness legs consume;
		// env LLMSAFESPACES_PERMISSION_ASK_DENY_BOUND, default 10m).
		BoardWorkers: boardWorkerSessions.isWorker,
		// Design 0073 lane 1 (§3): the ground-truth presence publisher —
		// LLMSAFESPACES_BOARD_PRESENCE_PUBLISHER, default ON since §11
		// lane 4 (env=false is the kill-switch). The sink injection is
		// the flag's ONLY construction effect: a nil sink (flag off /
		// deps unresolvable) leaves the authority, the fold, and every
		// existing surface byte-identical — the loop never starts and no
		// publication exists anywhere (pinned).
		PresenceSink: newBoardPresenceSinkForAuthority(),
	}
	a, err := sessionstate.New(cfg)
	if err != nil {
		// Degraded mode: durable cursor unavailable (staged rollout, chart
		// not yet carrying the platform/ subPath). Seq resets on restart
		// until the volume lands — visible, loud, never fatal at S1.
		log.Warn("sessionstate: durable cursor unavailable — running with non-durable seq (staged rollout?)",
			zap.String("dir", cfg.PlatformDir), zap.Error(err))
		cfg.PlatformDir = os.TempDir() + "/llmsafespaces-sessionstate-cursor"
		a, err = sessionstate.New(cfg)
		if err != nil {
			log.Error("sessionstate: authority construction failed — module disabled for this boot", zap.Error(err))
			return nil
		}
	}
	authority = a // the stall-wake closure's target
	// #2469: the compaction surface's publisher — the busy branch's
	// detached fire (and the pi boundary watcher's, and both idle
	// branches) publishes its start/completion/failure typed onto the
	// session surface through the same late-bound posture (the authority
	// exists only from here on; compactSession's callers run long after).
	// The ATOMIC seat (the #2515 review-r1 follow-up): the store is
	// race-clean against the leaked prior fires' reads.
	fn := a.PublishNotice
	compactNoticePublisherPtr.Store(&fn)
	return a
}

// emissionIDTranslator is the sessionstate Config.IDTranslator
// (#1817/#1821 piece 1, ruling A): harness session id → the platform
// PHRASE at the contract-stream emission surface, from the same
// short-id store the MCP surfaces read (session_shortids.go). Unresolved
// ids return "" — the authority passes the harness id through (the heal
// window) — and enqueue an asynchronous replica warm.
//
// #1817 piece 3 (r4 finding 1): the replica is populated ONLY by (a) the
// boot pull, (b) the on-miss pull that is invoked from MCP ref resolution,
// and (c) the agentd-MCP create_session round trip. The NORMAL frontend
// path (POST /sessions/new → EnsureSession → the Agent Adapter's
// CreateSession) registers only in the API's session_index and never
// pushes to the pod — the platform registry endpoint is pull-only. So a session created
// through the UI AFTER agentd boot is unknown to the replica: every
// contract-stream frame for it emitted the harness id and the fold join
// this PR fixes still missed (the headline symptom persisted for the
// common path). The "same TTL-cached registry the MCP surfaces read" was
// true of the MCP path but NOT of emission — there was no pull on emission.
//
// Fix: warm on miss. A miss here is an unresolved id in the LIVE emission
// path (not a caller looping on a typo), so enqueue it for the replica warm
// worker (session_ref.go). The pull is ASYNC because wireEvent runs under
// the authority lock (a synchronous HTTP pull would stall every emission);
// the worker coalesces a frame burst into one pull and backs off per id, so
// a hot stream costs neither a goroutine per frame nor a pull per frame. The
// current frame still passes the harness id through (heal window — never
// worse); the pull converges the replica so subsequent frames for the
// session carry the phrase.
//
// #2469: a miss is never silent. Every unresolved emission frame is
// counted (agentd_emission_unresolved_phrase_total) and the session's
// first miss warns ONCE at WARN (the never-works shape's smoke
// detector — a workspace whose whole live plane died to unresolved
// ids must be diagnosable from the pod alone; the #2367 owning-pod
// lesson applied at the emission seam). The miss also feeds the warm
// worker's REGISTER arm (#2469): after the pull (the pull cadence is
// the worker's contract — the register never gates it), the worker
// asks the platform to register the session (the idempotent mint), so
// the NEXT cycle's pull resolves the phrase and a session the index
// never learned (the #2470 registration-gap class — board workers,
// adapter-created rows the accident mint never saw) converges within
// the warm window instead of never.
func emissionIDTranslator(harnessID string) string {
	phrase := currentSessionShortIDs().shortIDFor(harnessID)
	if phrase == "" && harnessID != "" {
		recordEmissionUnresolved(harnessID)
		warmSessionShortIDsOnMiss(harnessID)
	}
	return phrase
}

// recordEmissionUnresolved counts the unresolved emission frame and
// warns once per session id (bounded: the warned set is pruned by the
// warm worker's own entry lifecycle — see warmEmissionWarned). Never
// blocks: emissionIDTranslator runs under the authority lock.
func recordEmissionUnresolved(harnessID string) {
	pkgOpsMetrics.RecordEmissionUnresolved(workspaceIDFromEnv())
	if emissionMissFirstWarn(harnessID) {
		log.Warn("sessionstate emission: unresolved phrase — frame leaves harness-keyed until the registry converges (#2469)",
			zap.String("session", harnessID))
	}
}

// startStateAuthorityReseed drives the boot reseed: opencode may not be
// reachable yet, so retry with backoff until the first success. Generation
// changes reseed through the same serialized path. After the first success
// the crash-window ledger replay runs (#1311: ReplayUnresolvedDeliveries
// had no production caller — accepted-but-unadmitted rows never re-drove
// admission after an agentd restart).
func startStateAuthorityReseed(ctx context.Context, a *sessionstate.Authority, reason sessionstate.ReseedReason) {
	if a == nil {
		return
	}
	go func() {
		backoff := 500 * time.Millisecond
		const maxBackoff = 15 * time.Second
		for {
			if ctx.Err() != nil {
				return
			}
			if err := a.Reseed(ctx, reason); err == nil {
				a.ReplayUnresolvedDeliveries(ctx)
				return
			} else if ctx.Err() == nil {
				log.Debug("sessionstate: boot reseed retry", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff*2 > maxBackoff {
				backoff = maxBackoff
			} else {
				backoff *= 2
			}
		}
	}()
}

// bootCapabilityReport builds the static capability report served on every
// snapshot frame (US-69.4). Provenance: the 0053 overlay anchor
// (AGENTD_IMAGE_VOLUME — the digest-pinned delivery the self-verify gate
// enforces); BYO/legacy bases report UNPINNED (the M4 wiring rejects
// authority-flag-on for them). Harness version: ONE bounded boot-time
// discovery call (the report is static afterwards — M3.1: no harness calls
// on hot paths). Supported actions (US-69.9): the regression-pinned trio
// unconditionally + the two boot-probed V2 routes (opencodeActionSurface);
// file delivery parts are NotSupported on opencode per D3.
func bootCapabilityReport(client *OpenCodeClient, supportedActions []abiv1.ActionType) *abiv1.CapabilityReport {
	provenance := abiv1.Provenance_PROVENANCE_PLATFORM_PINNED
	if os.Getenv("AGENTD_IMAGE_VOLUME") != "1" {
		provenance = abiv1.Provenance_PROVENANCE_UNPINNED
	}
	harnessVersion := "unknown"
	if client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if _, v, err := client.IsHealthy(ctx); err == nil && v != "" {
			harnessVersion = v
		}
		cancel()
	}
	return &abiv1.CapabilityReport{
		Provenance:             provenance,
		Harness:                "opencode",
		HarnessVersion:         harnessVersion,
		AgentdVersion:          version.Version,
		SupportedActions:       supportedActions,
		SupportedDeliveryParts: []abiv1.DeliveryPartKind{abiv1.DeliveryPartKind_DELIVERY_PART_KIND_TEXT},
		AbiVersion:             "1",
	}
}

// --- #944 (r1 f3): the disk-pressure notice at the agentd send seams ----
//
// The injector moved seams twice and was orphaned twice (the package's
// own doc); the #1372 Act migration routes the authority regime's message
// writes AROUND the API-side adapter Wrap — so the notice is injected
// HERE, where every authority-regime message write funnels regardless of
// entrypoint: the actor's send (sync Act) and the admitter's Admit
// (outbox Deliver). Pod-local statfs of the workspace volume — fresher
// than the CRD status the API-side reader consumes — with the SAME
// systemnotices tier/notice text (one source of truth). Fail-open by
// construction: a read error, unknown total, or below-threshold ratio
// return the text unchanged. Flag-off keeps the API-side Wrap — no
// double injection (the regimes are disjoint).

// podDiskUsage reports (used, total) bytes of the workspace volume. Var
// for tests (the agentAddrAtomic seam convention).
var podDiskUsage = func() (used, total uint64, err error) {
	dir := os.Getenv("LLMSAFESPACES_WORKSPACE_DIR")
	if dir == "" {
		dir = "/workspace"
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize)
	return (st.Blocks - st.Bfree - st.Bavail) * bs, st.Blocks * bs, nil
}

// withDiskNotice prepends the disk-pressure notice to an agent-bound
// message text when the workspace volume is at/above the warning tier
// (systemnotices' tiers, notice text, and ratio math — identical to the
// API-side injector).
func withDiskNotice(text string) string {
	used, total, err := podDiskUsage()
	if err != nil || total == 0 {
		return text
	}
	ratio := systemnotices.Ratio(int64(used), int64(total)) //nolint:gosec // statfs block counts bounded by the volume size (≤ EiB-class halves)
	notice := systemnotices.Notice(systemnotices.LevelForRatio(ratio), ratio)
	if notice == "" {
		return text
	}
	return notice + "\n\n" + text
}

// opencodeAdmitter is the US-69.7 admission seam implementation (the
// 2026-12-11 delivery incident's 2.x port): the admission rides the 2.x
// inbox prompt on the pod's opencode (localhost :4096, §D1 Basic
// credential) — the flat body {text, delivery, id} whose client-supplied
// id IS the entry-derived dedupe key (spike §8: the inbox is idempotent
// by id; live-verified 2026-12-11 on the 2.4.5 pod: same-id re-POST
// returns the existing exchange, no second user message).
type opencodeAdmitter struct {
	password string
	client   *OpenCodeClient
	// policy429 injects the retry policy (tests: a fake-clock policy);
	// nil = the env-resolved agent.Default429Policy().
	policy429 *agent.Provider429Policy
}

// post issues one Basic-auth JSON POST against the pod's opencode
// (:4096, §D1 credential) — the admitter's transport discipline, shared
// shape with the actor's post.
func (o opencodeAdmitter) post(ctx context.Context, path string, payload any, out any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, getAgentAddr()+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.SetBasicAuth("opencode", o.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("status %d: %s", resp.StatusCode, string(errBody))
	}
	if out != nil {
		return decodeStrict(io.LimitReader(resp.Body, 1<<20), out)
	}
	return nil
}

// Admit is the inbox prompt POST. since (the row's ledger stamp) is
// unused here: the inbox's keyed upsert (messageID) IS the
// idempotence — the pi seam is the windowed-text-scan dialect this
// parameter exists for (ledger.go's Admitter contract).
func (o opencodeAdmitter) Admit(ctx context.Context, sessionID, messageID, text, model string, since time.Time) (string, error) {
	_ = since
	if text == "" {
		return "", fmt.Errorf("admit: empty text")
	}
	text = withDiskNotice(text)
	// #1292b: the V2 prompt endpoint STRIPS per-prompt model overrides
	// (verified live: a steer body carrying glm-5.3 ran the session
	// default muse-spark). The model must be applied to the SESSION
	// before admission — the same contract as the adapter path's
	// SetSessionModel and the SwitchModel action ("pick a model →
	// session default changes"). Fail closed: a model the endpoint
	// rejects must fail the admission loudly, not silently run the
	// default.
	if model != "" {
		// Wire key is providerID on the pinned >= 1.18.15 (the repo's own
		// captured golden: {"id":"glm-5.3","providerID":"thekaocloud"},
		// #1119 stress finding 5) — "provider" is the <= 1.18.14 shape.
		wire := map[string]any{"id": model}
		if prov, id, ok := strings.Cut(model, "/"); ok && id != "" {
			wire = map[string]any{"id": id, "providerID": prov}
		}
		if err := o.post(ctx, "/api/session/"+sessionID+"/model", map[string]any{"model": wire}, nil); err != nil {
			return "", fmt.Errorf("admit: set session model: %w", err)
		}
	}
	return o.admitV2(ctx, sessionID, messageID, text)
}

// Admission429Budget reports the provider-429 worst-case wait reserve
// (the sessionstate.Admission429Budgeter seam): the delivery driver
// widens the DEFAULT admission budget by it so an instructed wait (the
// incident's "Try again in 300 seconds") fits INSIDE the admission's
// deadline instead of dying mid-wait and re-driving the ladder into
// the same truncation (PR #2314 review r3). The inbox POST itself never
// waits out a 429 (the prompt is asynchronous; the provider failure
// rides the stream, not the admission response) — the reserve is kept
// as-is.
func (o opencodeAdmitter) Admission429Budget() time.Duration {
	return agent.Effective429Policy(o.policy429).WorstCaseWaitBudget()
}

// admitV2 is the admission POST (the 2026-12-11 delivery incident):
// the 2.x inbox prompt (DialectV2's route, the ResumeTurn wire) with
// the FLAT body {text, delivery:"queue", id} — the entry-derived
// messageID IS the inbox id (spike §8: the inbox is idempotent by id —
// same-id re-POST returns the existing exchange, no second user
// message; live-verified on the 2.4.5 pod 2026-12-11). Queue delivery
// is admit-and-schedule (spike §9.3, ResumeTurn's own ruling): a prompt
// fired while a turn runs lands queued at the boundary, never steering
// the running turn.
// The returned id (the user message's store ID) is what the ledger's
// promotion correlation and MessagePresence evidence read.
func (o opencodeAdmitter) admitV2(ctx context.Context, sessionID, messageID, text string) (string, error) {
	body := map[string]any{
		"text":     text,
		"delivery": "queue",
		"id":       messageID,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	url := getAgentAddr() + (&opencode.DialectV2{}).SessionPromptPath(sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(agentd.AuthUsername, o.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if classified := classifyAdmission(sessionID, err); classified != nil {
			return "", classified
		}
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("admit: POST /api/session/%s/prompt returned %d: %s",
			sessionID, resp.StatusCode, string(errBody))
	}
	var envelope struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &envelope); err != nil {
		return "", fmt.Errorf("admit: decode 2.x prompt response: %w", err)
	}
	if envelope.Data.ID == "" {
		return "", fmt.Errorf("admit: 2.x prompt response carried no id")
	}
	return envelope.Data.ID, nil
}

// newSessionInterrupter builds the #1342 force-path interrupt: the Act
// interrupt verb through the opencode seam (the 2.x interrupt route).
// The restart path holds this seam and learns nothing about opencode
// wire shapes (Rule 12).
func newSessionInterrupter(password string) sessionInterrupter {
	// #2285 review r2: the seam client is constructed PER CALL, inside
	// the closure: the construction sites (main.go, sidecar_mode.go) run
	// before the opencode child answers, and a per-call client carries
	// no boot-window state. Client.Abort is the 2.x interrupt route. The
	// #1342 force-path interrupt (the session-aware restart's force leg,
	// the relay kill, the wedge restart) rides it. I7 by construction:
	// the interrupt mutates turn state only, never ledger/entry state.
	return func(ctx context.Context, sessionID string) error {
		return seamClientWithPassword(password).Abort(ctx, sessionID)
	}
}

// --- US-69.9: the typed-actions seam (design 0055 M1 op 5) ---------------

// opencodeActor implements sessionstate.Actor: the frozen-union verbs
// against the pod's opencode (localhost :4096, §D1 Basic credential — the
// admitter's transport discipline). Route selection is measured fact, not
// assumption: the seam-routed verbs (interrupt, model, question/
// permission reply, the #1372 sessions verbs, and — #2145 — compact)
// are declared unconditionally; the one unpinned route (switchAgent) is
// boot-probed — never trust route presence across pinned versions.

// opencodeActionSurface probes the unpinned switchAgent route and
// returns the actor plus the capability declaration the boot report
// carries.
func opencodeActionSurface(client *OpenCodeClient, password string) (sessionstate.Actor, []abiv1.ActionType) {
	actions := []abiv1.ActionType{
		abiv1.ActionType_ACTION_TYPE_INTERRUPT,
		abiv1.ActionType_ACTION_TYPE_SWITCH_MODEL,
		abiv1.ActionType_ACTION_TYPE_ANSWER_QUESTION,
		// #1372 (S1 completion): the sessions-cluster verbs. Declared
		// unconditionally — they ride the seam's ported verbs, the same
		// confidence class as the trio above; the boot probe below stays
		// for the unpinned routes only.
		abiv1.ActionType_ACTION_TYPE_CREATE_SESSION,
		abiv1.ActionType_ACTION_TYPE_SEND,
		abiv1.ActionType_ACTION_TYPE_DELETE_SESSION,
		abiv1.ActionType_ACTION_TYPE_RENAME_SESSION,
		// #2145: compact rides the V1 summarize route (compactSession in
		// compact.go — the MCP compact tool's production route), NOT the
		// V2 /api/session/:id/compact endpoint (absent — 503 — on pinned
		// 1.18.15, which is why the old probe left the verb undeclared
		// and the frontend /compact action returned unimplemented).
		// Declared unconditionally: same V1-route confidence class as
		// the sessions verbs above.
		abiv1.ActionType_ACTION_TYPE_COMPACT,
	}
	switchAgent, agentKey := probeActionRoutes(client)
	if switchAgent {
		actions = append(actions, abiv1.ActionType_ACTION_TYPE_SWITCH_AGENT)
	}
	return opencodeActor{password: password, agentKey: agentKey}, actions
}

// probeActionRoutes measures whether the pinned opencode serves the
// switchAgent V2 route. Discrimination (the established
// probeCapabilities discipline): route present → typed 400 (missing-key
// validation error, JSON); route absent → catch-all 204 / non-JSON 404.
// The switchAgent probe also learns the body's required key name (the
// same missing-key pointer that revealed the model id/modelID split).
//
// #2145: compact no longer rides the probe — the compact verb executes
// through compactSession (the V1 summarize route), so its declaration is
// unconditional (opencodeActionSurface), the same confidence class as
// the other V1-route verbs. Only switchAgent (a V2 route) stays probed.
func probeActionRoutes(client *OpenCodeClient) (switchAgent bool, agentKey string) {
	agentKey = "agentID" // pinned floor default; a positive probe overrides
	if client == nil {
		return false, agentKey
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	const probeSID = "00000000000000000000000000"
	if code, body := postHarnessRaw(ctx, client.password, "/api/session/"+probeSID+"/switchAgent", map[string]any{}); code == 400 {
		switchAgent = true
		if m := missingAgentKeyRe.FindSubmatch(body); m != nil {
			agentKey = string(m[1])
		}
	}
	return switchAgent, agentKey
}

var missingAgentKeyRe = regexp.MustCompile(`Missing key \[\\"?([a-zA-Z]+)\\"?\]`)

// postHarnessRaw is the probe transport: one POST, status + body back.
func postHarnessRaw(ctx context.Context, password, path string, body any) (int, []byte) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, getAgentAddr()+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil
	}
	req.SetBasicAuth(agentd.AuthUsername, password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, data
}

// opencodeActor executes the typed actions against opencode.
type opencodeActor struct {
	password string
	// agentKey is the switchAgent body key (boot-probed).
	agentKey string
}

func (o opencodeActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	switch a := req.GetAction().(type) {
	case *abiv1.ActionRequest_Interrupt:
		// Force and the stop escalation (tsk-ember-pelican-supports) are
		// pi's: there the child serving a session is its own process and
		// killing it stops that session only. opencode serves EVERY
		// session from one process, and its abort is handled by its HTTP
		// server, not by the turn's tool call, so a busy tool never
		// blocks it. Killing opencode would stop every session in the
		// workspace; a wedged opencode process is the process-wide
		// restart's job (the #2045 admission canary, the #2761 stall
		// watchdog's escalation). Force is therefore answered with the
		// normal abort, and the outcome says so.
		done := &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{
			Outcome: abiv1.InterruptOutcome_INTERRUPT_OUTCOME_ABORTED,
		}}}
		// The seam's Abort (the 2.x interrupt route). I7:
		// non-destructive by construction — this interrupts the harness
		// turn only; ledger/entry states are never touched here.
		if err := o.seamV2().Abort(ctx, sessionID); err != nil {
			return nil, seamErrToConnect(err)
		}
		return done, nil

	case *abiv1.ActionRequest_SwitchModel:
		m := a.SwitchModel.GetModel()
		// providerID key — the captured >= 1.18.15 golden (#1293 r1: the
		// pre-existing "provider" key contradicts it, same wire-drift class).
		wire := map[string]any{"id": m.GetId()}
		if m.GetProvider() != "" {
			wire["providerID"] = m.GetProvider()
		}
		if _, err := o.post(ctx, "/api/session/"+sessionID+"/model", map[string]any{"model": wire}, nil); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_SwitchModel{SwitchModel: &abiv1.SwitchModelResult{Model: m}}}, nil

	case *abiv1.ActionRequest_SwitchAgent:
		if _, err := o.post(ctx, "/api/session/"+sessionID+"/switchAgent", map[string]any{o.agentKey: a.SwitchAgent.GetAgentId()}, nil); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_SwitchAgent{SwitchAgent: &abiv1.SwitchAgentResult{AgentId: a.SwitchAgent.GetAgentId()}}}, nil

	case *abiv1.ActionRequest_AnswerQuestion:
		return o.answerQuestionV2(ctx, sessionID, a.AnswerQuestion)

	case *abiv1.ActionRequest_Compact:
		// #2145: ONE mechanism — compactSession (compact.go), the V1
		// summarize route the MCP compact tool rides. The old arm posted
		// the V2 /api/session/{id}/compact route, which the pinned
		// opencode does not serve (absent — 503 — on 1.18.15): the boot
		// probe therefore never declared action.compact and the typed
		// action surfaced unimplemented while the MCP tool kept working
		// on this very route. Empty model = the session's current model
		// (compactSession's natural default). The action's HTTP surface
		// is the ABI's frozen empty CompactResult; the observable
		// compaction is the summarize write + the compaction events the
		// harness emits on the stream.
		if _, err := compactSession(ctx, seamClientWithPassword(o.password), sessionID, ""); err != nil {
			if isSessionNotFoundErr(err) {
				return nil, connect.NewError(connect.CodeNotFound, err)
			}
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Compact{Compact: &abiv1.CompactResult{}}}, nil

	case *abiv1.ActionRequest_CreateSession:
		// The seam's SessionCreate (validated shape, the ported verb).
		// The created row comes back id-first; the ABI session is the
		// thin shape (id + requested title + idle) — the full row rides
		// the session list.
		title := a.CreateSession.GetTitle()
		sid, err := o.seamV2().SessionCreate(ctx, title)
		if err != nil {
			return nil, seamErrToConnect(err)
		}
		// #2470 user-session variant: register AT THE MINT — the
		// creation seam that just minted the harness session asks
		// the control plane to register it before returning (the
		// #2474 spawner fix's shape; idempotent with the caller's
		// own API-side registration). Best-effort: a degraded mint
		// logs, the warm arms converge, creation never fails.
		if _, ok := registerFreshSessionAtMint(ctx, sid); !ok {
			log.Warn("opencode actor: create-session mint registration degraded (session still created)",
				zap.String("session", sid))
		}
		s := &session.Session{ID: sid, WorkspaceID: "", Title: title, Status: session.StatusIdle}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_CreateSession{
			CreateSession: &abiv1.CreateSessionResult{Session: sessionToABI(s)},
		}}, nil

	case *abiv1.ActionRequest_Send:
		sa := a.Send
		// The sync-send translation is the ported seam contract (the
		// 2026-12-11 delivery incident: prompt + the bounded await of
		// the turn's terminal exchange, loopback_v2.go). The result is
		// the FLAT 2.x translation (id + text + model): the full part
		// stream lives on the SSE plane. The model selector obeys the MessageModelOverrideWire
		// expressibility discipline (the API-side extractPromptModel
		// contract: "a bad selector should degrade to default-model
		// routing, not reject the user's message"): expressible →
		// providerID/modelID (the 2.x session-model route's string
		// form); unexpressible shapes (bare flat ids, empty tails —
		// the shapes SplitModelRef rejects before any wire call) → ""
		// → the session default applies (review r1).
		model := ""
		if wire, ok := opencode.MessageModelOverrideWire(modelRefFromABI(sa.GetModel())); ok {
			model = wire["providerID"] + "/" + wire["modelID"]
		}
		res, err := o.seamV2().SessionSend(ctx, sessionID, withDiskNotice(sa.GetText()), model, nil)
		if err != nil {
			return nil, seamErrToConnect(err)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Send{
			Send: &abiv1.SendResult{Message: sendResultToABI(res, sessionID)},
		}}, nil

	case *abiv1.ActionRequest_DeleteSession:
		// The seam's SessionDelete (204 on hit; the typed 404 an
		// idempotent miss per the #2176 rule).
		if err := o.seamV2().SessionDelete(ctx, sessionID); err != nil {
			return nil, seamErrToConnect(err)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_DeleteSession{
			DeleteSession: &abiv1.DeleteSessionResult{},
		}}, nil

	case *abiv1.ActionRequest_RenameSession:
		// The seam's SessionRename (PATCH /api/session/:id {title} → 204).
		if err := o.seamV2().SessionRename(ctx, sessionID, a.RenameSession.GetTitle()); err != nil {
			return nil, seamErrToConnect(err)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_RenameSession{
			RenameSession: &abiv1.RenameSessionResult{},
		}}, nil

	default:
		return nil, fmt.Errorf("opencodeActor: unhandled action %T", a)
	}
}

// answerQuestionV2 is the AnswerQuestion arm (#2238): questions are
// FORMS (frm_ ids, session-scoped reply/cancel routes,
// {answer: {fieldKey: value}} bodies) and permission replies carry the
// renamed decision key — the routes and body shapes come from the seam
// (DialectV2's path methods + ask_v2.go's builders). Reject on a
// question-kind id is the
// DISMISS exit (the form-cancel route; its 404 is the absence signal
// the fold's resolve-by-absence consumes), reject on a permission id is
// the deny forward (the #2127 deny bound rides this arm), the reply
// vocabulary is permission-only (a non-reject reply on a question-kind
// id is the loud InvalidArgument), and the options arm answers the
// question-kind route first with the permission-kind fallback for
// unprefixed ids (the legacy probe order). The
// form's field keys are read from the form-detail route — the ABI
// InputRequest carries option labels, never the 2.x keys.
func (o opencodeActor) answerQuestionV2(ctx context.Context, sessionID string, ans *abiv1.AnswerInputAction) (*abiv1.ActionResult, error) {
	d2 := &opencode.DialectV2{}
	id := ans.GetInputId()
	kind := d2.KindByPrefix(id)
	result := &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: id}}}
	if ans.GetReply() != "" {
		if ans.GetReply() == "reject" {
			if kind == "question" {
				// The dismiss exit on a form: the cancel route (DELETE);
				// a 404 → the typed NotFound surfaces for the fold (the
				// ask is gone — exactly S6).
				if _, _, err := o.do(ctx, http.MethodDelete, d2.FormCancelPath(sessionID, id), nil, nil); err != nil {
					return nil, err
				}
				return result, nil
			}
			// The deny: the permission reply with the reject decision
			// and the optional feedback message.
			if _, err := o.post(ctx, d2.PermissionReplyPath(sessionID, id), opencode.PermissionReplyBodyV2("reject", ans.GetMessage()), nil); err != nil {
				return nil, err
			}
			return result, nil
		}
		if kind == "question" {
			// A non-reject reply vocabulary on a form id is a malformed
			// ask — surface it loudly.
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("answer_question reply vocabulary is permission-only; input %s is a question (use option_ids/custom_text)", id))
		}
		if _, err := o.post(ctx, d2.PermissionReplyPath(sessionID, id), opencode.PermissionReplyBodyV2(ans.GetReply(), ans.GetMessage()), nil); err != nil {
			return nil, err
		}
		return result, nil
	}
	// The options arm: selected labels and/or free text.
	options := append([]string{}, ans.GetOptionIds()...)
	if ans.GetCustomText() != "" {
		options = append(options, ans.GetCustomText())
	}
	if kind == "permission" {
		decision := "once"
		if len(options) > 0 {
			decision = options[0] // "once"|"always"|"reject" ride the same field
		}
		if _, err := o.post(ctx, d2.PermissionReplyPath(sessionID, id), opencode.PermissionReplyBodyV2(decision, ""), nil); err != nil {
			return nil, err
		}
		return result, nil
	}
	// The question arm: read the form (the field keys), build the
	// answer, POST the reply. A 404 on the form route is the absence
	// signal for question-kind ids (the fold's resolve-by-absence);
	// UNPREFIXED ids fall back to the permission reply (the legacy probe
	// order).
	code, raw, err := o.do(ctx, http.MethodGet, d2.FormDetailPath(sessionID, id), nil, nil)
	if err != nil {
		if code == http.StatusNotFound && kind == "" {
			decision := "once"
			if len(options) > 0 {
				decision = options[0]
			}
			if _, perr := o.post(ctx, d2.PermissionReplyPath(sessionID, id), opencode.PermissionReplyBodyV2(decision, ""), nil); perr != nil {
				return nil, perr
			}
			return result, nil
		}
		return nil, err
	}
	body, berr := opencode.FormReplyBodyV2(raw, options)
	if berr != nil {
		return nil, connect.NewError(connect.CodeInternal, berr)
	}
	if _, err := o.post(ctx, d2.FormReplyPath(sessionID, id), body, nil); err != nil {
		return nil, err
	}
	return result, nil
}

// post is the POST transport for the verbs that ignore the response
// body; do returns it.
func (o opencodeActor) post(ctx context.Context, path string, body any, out any) (int, error) {
	code, _, err := o.do(ctx, http.MethodPost, path, body, out)
	return code, err
}

// seamV2 routes one action through the ONE harness-selection point
// (seam_client.go — the mcp_seam_selection pin's rule: no call site
// constructs a harness client itself): the port's verbs
// (send/create/rename/delete/abort). Constructed per call (agent-addr
// changes ride through).
func (o opencodeActor) seamV2() agent.SeamClient {
	return seamClientWithPassword(o.password)
}

// seamErrToConnect maps the seam client's error family onto the Act
// op's connect codes — the typed not-found verdict surfaces NotFound,
// everything else Internal with the
// seam's own error text (it already carries route + status + body).
func seamErrToConnect(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, agent.ErrSessionNotFound) {
		return connect.NewError(connect.CodeNotFound, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

// sendResultToABI renders the seam SendResult (the 2.x sync-send's
// flat translation) as the ABI message: id + text + model. The part
// stream, cost, and time ride the session's SSE plane — this is the
// response envelope, not the transcript.
func sendResultToABI(res *agent.SendResult, sessionID string) *abiv1.Message {
	if res == nil {
		return nil
	}
	m := &abiv1.Message{
		Id:        res.MessageID,
		SessionId: sessionID,
		Type:      abiv1.MessageType_MESSAGE_TYPE_ASSISTANT,
		Text:      res.Text,
	}
	if res.ModelID != "" {
		m.Model = &abiv1.ModelRef{Id: res.ModelID}
	}
	return m
}

// do is the action transport: one Basic-auth JSON request, expect 2xx. A
// non-2xx returns a typed connect error so the Act op surfaces the
// harness's status (InvalidArgument/NotFound etc.) instead of a generic
// 500. The response body is returned (bounded) for the caller's
// translation.
func (o opencodeActor) do(ctx context.Context, method, path string, body any, out any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, getAgentAddr()+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(agentd.AuthUsername, o.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode >= 400 {
		code := connect.CodeInternal
		switch resp.StatusCode {
		case http.StatusBadRequest:
			code = connect.CodeInvalidArgument
		case http.StatusNotFound:
			code = connect.CodeNotFound
		case http.StatusUnauthorized:
			code = connect.CodeUnauthenticated
		}
		return resp.StatusCode, nil, connect.NewError(code, fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, string(data)))
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, data, err
		}
	}
	return resp.StatusCode, data, nil
}

// --- #1372: contract ↔ ABI converters for the sessions verbs -----------
//
// The wiring-side halves (the opencode seam's questionToABI/
// permissionToABI are the precedent); the API-side halves live beside
// inputRequestFromABI in the handlers. The parity pins (handler tests)
// hold both sides to the contract JSON.

func modelRefFromABI(m *abiv1.ModelRef) *session.ModelRef {
	if m == nil {
		return nil
	}
	return &session.ModelRef{ID: m.GetId(), Provider: m.GetProvider()}
}

func modelRefToABI(m *session.ModelRef) *abiv1.ModelRef {
	if m == nil {
		return nil
	}
	return &abiv1.ModelRef{Id: m.ID, Provider: m.Provider}
}

func sessionStatusToABI(s session.Status) abiv1.SessionStatus {
	switch s {
	case session.StatusIdle:
		return abiv1.SessionStatus_SESSION_STATUS_IDLE
	case session.StatusBusy:
		return abiv1.SessionStatus_SESSION_STATUS_BUSY
	case session.StatusError:
		return abiv1.SessionStatus_SESSION_STATUS_ERROR
	case session.StatusCompacting:
		return abiv1.SessionStatus_SESSION_STATUS_COMPACTING
	case session.StatusArchived:
		return abiv1.SessionStatus_SESSION_STATUS_ARCHIVED
	default:
		return abiv1.SessionStatus_SESSION_STATUS_UNKNOWN
	}
}

func costToABI(c *session.Cost) *abiv1.Cost {
	if c == nil {
		return nil
	}
	return &abiv1.Cost{
		InputTokens:      c.InputTokens,
		OutputTokens:     c.OutputTokens,
		ReasoningTokens:  c.ReasoningTokens,
		CacheReadTokens:  c.CacheReadTokens,
		CacheWriteTokens: c.CacheWriteTokens,
		TotalTokens:      c.TotalTokens,
		CostUsd:          c.CostUSD,
	}
}

func timeRangeToABI(tr *session.TimeRange) *abiv1.TimeRange {
	if tr == nil {
		return nil
	}
	out := &abiv1.TimeRange{}
	if !tr.StartedAt.IsZero() {
		out.StartedAt = timestamppb.New(tr.StartedAt)
	}
	if tr.CompletedAt != nil {
		out.CompletedAt = timestamppb.New(*tr.CompletedAt)
	}
	return out
}

func sessionToABI(s *session.Session) *abiv1.Session {
	if s == nil {
		return nil
	}
	return &abiv1.Session{
		Id:          s.ID,
		WorkspaceId: s.WorkspaceID,
		ParentId:    s.ParentID,
		Title:       s.Title,
		AgentId:     s.AgentID,
		Model:       modelRefToABI(s.Model),
		Status:      sessionStatusToABI(s.Status),
		Cost:        costToABI(s.Cost),
		Time:        timeRangeToABI(s.Time),
		Summary:     s.Summary,
		Archived:    s.Archived,
	}
}

func messageStatusToABI(t session.MessageType) abiv1.MessageType {
	switch t {
	case session.MessageUser:
		return abiv1.MessageType_MESSAGE_TYPE_USER
	case session.MessageAssistant:
		return abiv1.MessageType_MESSAGE_TYPE_ASSISTANT
	case session.MessageShell:
		return abiv1.MessageType_MESSAGE_TYPE_SHELL
	case session.MessageAgentSwitch:
		return abiv1.MessageType_MESSAGE_TYPE_AGENT_SWITCH
	case session.MessageModelSwitch:
		return abiv1.MessageType_MESSAGE_TYPE_MODEL_SWITCH
	case session.MessageCompaction:
		return abiv1.MessageType_MESSAGE_TYPE_COMPACTION
	case session.MessageSystem:
		return abiv1.MessageType_MESSAGE_TYPE_SYSTEM
	default:
		return abiv1.MessageType_MESSAGE_TYPE_UNSPECIFIED
	}
}

func toolStatusToABI(s session.ToolStatus) abiv1.ToolStatus {
	switch s {
	case session.ToolStatusPending:
		return abiv1.ToolStatus_TOOL_STATUS_PENDING
	case session.ToolStatusRunning:
		return abiv1.ToolStatus_TOOL_STATUS_RUNNING
	case session.ToolStatusCompleted:
		return abiv1.ToolStatus_TOOL_STATUS_COMPLETED
	case session.ToolStatusError:
		return abiv1.ToolStatus_TOOL_STATUS_ERROR
	default:
		return abiv1.ToolStatus_TOOL_STATUS_UNSPECIFIED
	}
}

func changeStatusToABI(s session.ChangeStatus) abiv1.ChangeStatus {
	switch s {
	case session.ChangeAdded:
		return abiv1.ChangeStatus_CHANGE_STATUS_ADDED
	case session.ChangeModified:
		return abiv1.ChangeStatus_CHANGE_STATUS_MODIFIED
	case session.ChangeDeleted:
		return abiv1.ChangeStatus_CHANGE_STATUS_DELETED
	case session.ChangeRenamed:
		return abiv1.ChangeStatus_CHANGE_STATUS_RENAMED
	default:
		return abiv1.ChangeStatus_CHANGE_STATUS_UNSPECIFIED
	}
}

func partToABI(p session.Part) *abiv1.Part {
	out := &abiv1.Part{Id: p.ID}
	switch p.Type {
	case session.PartText:
		out.Type = abiv1.PartType_PART_TYPE_TEXT
		out.Payload = &abiv1.Part_Text{Text: p.Text}
	case session.PartReasoning:
		out.Type = abiv1.PartType_PART_TYPE_REASONING
		out.Payload = &abiv1.Part_Reasoning{Reasoning: p.Reasoning}
	case session.PartTool:
		if p.Tool == nil {
			return nil
		}
		out.Type = abiv1.PartType_PART_TYPE_TOOL
		tool := &abiv1.ToolPart{
			CallId: p.Tool.CallID,
			Name:   p.Tool.Name,
			Input:  p.Tool.Input,
			Output: p.Tool.Output,
			State:  &abiv1.ToolState{Status: toolStatusToABI(p.Tool.State.Status), Error: p.Tool.State.Error},
		}
		if p.Tool.State.StartedAt != nil {
			tool.State.StartedAt = timestamppb.New(*p.Tool.State.StartedAt)
		}
		if p.Tool.State.CompletedAt != nil {
			tool.State.CompletedAt = timestamppb.New(*p.Tool.State.CompletedAt)
		}
		out.Payload = &abiv1.Part_Tool{Tool: tool}
	case session.PartFileChange:
		if p.FileChange == nil {
			return nil
		}
		out.Type = abiv1.PartType_PART_TYPE_FILE_CHANGE
		out.Payload = &abiv1.Part_FileChange{FileChange: &abiv1.FileDiff{
			Path:      p.FileChange.Path,
			OldPath:   p.FileChange.OldPath,
			Status:    changeStatusToABI(p.FileChange.Status),
			Patch:     p.FileChange.Patch,
			Additions: int32(p.FileChange.Additions), //nolint:gosec // display-only diff counts
			Deletions: int32(p.FileChange.Deletions), //nolint:gosec // display-only diff counts
		}}
	case session.PartCustom:
		if p.Custom == nil {
			return nil
		}
		out.Type = abiv1.PartType_PART_TYPE_CUSTOM
		out.Payload = &abiv1.Part_Custom{Custom: &abiv1.CustomPart{Kind: p.Custom.Kind, Data: p.Custom.Data}}
	default:
		return nil
	}
	return out
}

func messageToABI(m *session.Message) *abiv1.Message {
	if m == nil {
		return nil
	}
	out := &abiv1.Message{
		Id:        m.ID,
		SessionId: m.SessionID,
		Type:      messageStatusToABI(m.Type),
		Text:      m.Text,
		Command:   m.Command,
		FromAgent: m.FromAgent,
		ToAgent:   m.ToAgent,
		FromModel: modelRefToABI(m.FromModel),
		ToModel:   modelRefToABI(m.ToModel),
		Model:     modelRefToABI(m.Model),
		Cost:      costToABI(m.Cost),
	}
	if m.CreatedAt != nil {
		out.CreatedAt = timestamppb.New(*m.CreatedAt)
	}
	if m.ExitCode != nil {
		out.ExitCode = proto.Int32(int32(*m.ExitCode)) //nolint:gosec // display-only
	}
	if m.Error != nil {
		out.Error = &abiv1.Error{Code: m.Error.Code, Message: m.Error.Message}
	}
	for _, p := range m.Parts {
		if ap := partToABI(p); ap != nil {
			out.Parts = append(out.Parts, ap)
		}
	}
	return out
}

// PendingInputs is the lease diff's truth source: the live ask registries
// with STRICT failure semantics — anything but a clean 200-with-valid-JSON
// on each endpoint is an error (the caller skips the diff), because a
// transient 5xx on /question must never read as "no questions asked"
// (the r1 review's resolve/appeared flap). 404 and connection-refused are
// ALSO errors here, not absence: unlike the boot reseed (which treats
// them as never-had-questions), the lease pass runs against a live
// opencode that was answering moments ago — a refused connection is
// indeterminate, and skipping one 15s tick is free.
func (r opencodeStoreReader) PendingInputs(ctx context.Context) (map[string][]*abiv1.InputRequest, error) {
	out := map[string][]*abiv1.InputRequest{}
	qs, err := r.fetchQuestionListStrict(ctx)
	if err != nil {
		return nil, err
	}
	for _, q := range qs {
		if q.SessionID == "" || q.ID == "" {
			continue
		}
		out[q.SessionID] = append(out[q.SessionID], questionToABI(q))
	}
	ps, err := r.fetchPermissionListStrict(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.SessionID == "" || p.ID == "" {
			continue
		}
		out[p.SessionID] = append(out[p.SessionID], permissionToABI(p))
	}
	return out, nil
}

// fetchQuestionListStrict is fetchQuestionList's lease-semantics twin:
// every failure mode (transport, non-2xx, malformed body, item parse)
// is an error — the caller must treat the list as indeterminate, never
// empty.
func (r opencodeStoreReader) fetchQuestionListStrict(ctx context.Context) ([]*agent.QuestionRequest, error) {
	return fetchListStrict(ctx, r.client, (&opencode.DialectV2{}).FormListPath(), (&opencode.DialectV2{}).ParseQuestionListItem)
}

// fetchPermissionListStrict is fetchQuestionListStrict's permission
// twin (/api/permission/request).
func (r opencodeStoreReader) fetchPermissionListStrict(ctx context.Context) ([]*agent.PermissionRequest, error) {
	return fetchListStrict(ctx, r.client, (&opencode.DialectV2{}).PermissionListPath(), (&opencode.DialectV2{}).ParsePermissionListItem)
}

// fetchListStrict is fetchList with lease semantics: every failure mode
// (transport, non-2xx, malformed body, item parse) is an error — the
// caller must treat the list as indeterminate, never empty. The list
// body is the {data} envelope (opencode.ParseAskListV2).
func fetchListStrict[T any](ctx context.Context, client *OpenCodeClient, path string, parse func(json.RawMessage) (T, error)) ([]T, error) {
	resp, err := client.doRequest(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("lease gather %s: %w", path, err)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("lease gather %s: status %d", path, resp.StatusCode)
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, fmt.Errorf("lease gather %s: read: %w", path, rerr)
	}
	items, uerr := opencode.ParseAskListV2(raw)
	if uerr != nil || strings.TrimSpace(string(raw)) == "null" {
		return nil, fmt.Errorf("lease gather %s: malformed body", path)
	}
	out := make([]T, 0, len(items))
	for _, item := range items {
		v, perr := parse(item)
		if perr != nil {
			return nil, fmt.Errorf("lease gather %s: item parse: %w", path, perr)
		}
		out = append(out, v)
	}
	return out, nil
}

// askToolFinishedFrom is agentd's own evidence for a lost ask (design 0081
// §3C): the asking tool part COMPLETED = answered (its resolution event was
// missed); running or errored = lost to the restart (the zombie sweep
// settles orphaned parts to error, so error is never read as answered). A
// ref with no ids, or a part not found, is no evidence (false, nil). A read
// error is returned: recovery keeps the ask (fail toward re-showing).
func askToolFinishedFrom(client *OpenCodeClient) func(ctx context.Context, sessionID string, tool *abiv1.ToolRef) (bool, error) {
	return func(ctx context.Context, sessionID string, tool *abiv1.ToolRef) (bool, error) {
		if tool.GetMessageId() == "" || tool.GetCallId() == "" {
			return false, nil
		}
		part, found, err := (&harnessZombieSweeper{client: client}).readToolPartByCall(ctx, sessionID, tool.GetMessageId(), tool.GetCallId())
		if err != nil || !found || part.State == nil {
			return false, err
		}
		return part.State.Status == "completed", nil
	}
}
