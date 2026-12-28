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
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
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
	// gen is the fold's construction-pinned generation verdict (#2238,
	// the 2.4.5 port): EVERY harness-facing store arm this reader
	// serves dispatches on it — the pending-ask lists + the ask/reply
	// routes (V1's bare-array /question + /permission vs the 2.x
	// /api/form + /api/permission/request behind the {data} envelope),
	// the live-turn registry read (V1 GET /session/status vs the 2.x
	// presence-only GET /api/session/active), and the message-evidence
	// walk (V1's X-Next-Cursor pages vs the 2.x body-cursored typed
	// union). nil (degraded construction) serves the V1 arms.
	gen *ocAskGeneration
}

// --- #2238: the fold wiring's generation dispatch -----------------------
//
// ocAskGeneration is the fold's construction-time server-generation
// verdict for EVERY harness-facing store arm the wiring serves (the
// pending-ask lists, the ask/reply routes, the live-turn registry
// read, and the message-evidence walk): GET /api/info answered
// 200-JSON carrying a "version" string ⇒ opencode 2.x (the rewritten
// HttpApi); any other HTTP answer ⇒ the 1.x line (1.18.x serves the
// web-app HTML catch-all there — the status code carries no
// information, only the decoded body does; the capabilities.go
// /api/info discipline, agentd-local twin). A transport failure is
// INDEFINITE — opencode is not yet up (the supervisor spawns it after
// the authority wires) — and leaves the pin unresolved: the interim
// serves the V1 arms byte-identically and the next store-surface call
// re-probes, so the verdict converges exactly when the boot reseed's
// retry loop does (opencode answering). Only a 2.x verdict LATCHES for
// the authority's lifetime (no 1.x server answers a versioned JSON
// /api/info). V1 evidence is held, never final: a 2.x server's boot
// window can answer the same shape (the 2026-12-27 e845e1d1 incident),
// so the pin converges on the process latch and re-probes at most every
// askGenerationReprobeEvery.
type ocAskGeneration struct {
	mu      sync.Mutex
	client  *OpenCodeClient
	verdict bool
	done    bool
	// lastV1Probe stamps the last V1-evidence probe: a V1 answer is
	// never latched for good (a boot-window answer from a 2.x server
	// looks the same), so the pin re-probes at most every
	// askGenerationReprobeEvery while it reads V1.
	lastV1Probe time.Time
}

// askGenerationReprobeEvery bounds the V1-verdict re-probe cadence of
// the fold's ask-surface pin (a var so tests can shorten it).
var askGenerationReprobeEvery = 30 * time.Second

// newOCAskGeneration builds the pin; newStateAuthority resolves it once
// at the construction entry (the construction-time dispatch).
func newOCAskGeneration(client *OpenCodeClient) *ocAskGeneration {
	return &ocAskGeneration{client: client}
}

// v2 reports the pinned verdict, probing (bounded) while unresolved.
// The lock spans the probe: callers are the fold's store-surface reads
// (the reseed/lease cadence, the deny forward, the reconcile sweeps)
// — the serialization IS the once-ness, and a latched verdict is a
// locked bool read. One pass's arms can never mix generations: every
// dispatch in a store read consults the same verdict under the same
// latch discipline.
func (g *ocAskGeneration) v2(ctx context.Context) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return g.verdict
	}
	// The process latch flipped to 2.x (the boot resolver or its V1
	// re-verify loop): converge without a probe of our own.
	if agentdServerGeneration.Load() {
		g.verdict, g.done = true, true
		return true
	}
	if !g.lastV1Probe.IsZero() && time.Since(g.lastV1Probe) < askGenerationReprobeEvery {
		return g.verdict
	}
	if v2, definitive := probeServerGeneration(ctx, g.client); definitive {
		if v2 {
			// 2.x is the only final verdict: no 1.x server answers
			// /api/info with a versioned JSON body.
			g.verdict, g.done = true, true
		} else {
			// V1 evidence: hold it, re-probe on the bounded cadence.
			g.verdict = false
			g.lastV1Probe = time.Now()
		}
	}
	return g.verdict
}

// probeServerGeneration is the ONE bounded /api/info read behind the
// pin: 200-JSON carrying a version string ⇒ 2.x (definitive); any other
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

// fetchLiveTurnRegistry reads the live-turn registry through the
// construction-pinned generation arm (#2238): V1's GET /session/status
// (byte-identical — the five-value vocabulary), or the 2.x
// presence-only GET /api/session/active (GetSessionActiveMap, the
// client's mirrored twin: presence renders as "busy" — the lane-6
// live-turn word — and absence = idle). One verdict per fold: the
// registry read can never mix generations with the ask lists or the
// message-evidence walk. An unreadable registry stays the conservative
// liveUnknown=true posture on BOTH arms (the settle retries on the
// next 15s pass, never mis-fires mid-turn).
func (r opencodeStoreReader) fetchLiveTurnRegistry(ctx context.Context) (map[string]string, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return r.client.GetSessionActiveMap(ctx)
	}
	return r.client.GetSessionStatuses(ctx)
}

// fetchQuestionList gathers the pending QUESTION asks through the
// construction-pinned generation arm — V1's bare-array /question list
// (byte-identical), or the 2.x global /api/form list behind the {data}
// envelope with DialectV2's form parser. The LENIENT pending-inputs
// posture (fetchList): unreachable/unimplemented routes are an
// authoritative empty; a corrupted 200 is not.
func (r opencodeStoreReader) fetchQuestionList(ctx context.Context) ([]*agent.QuestionRequest, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return fetchList(ctx, r.client, (&opencode.DialectV2{}).FormListPath(), opencode.ParseAskListV2, (&opencode.DialectV2{}).ParseQuestionListItem)
	}
	return fetchList(ctx, r.client, "/question", unwrapBareItemList, (&opencode.Dialect{}).ParseQuestionListItem)
}

// fetchPermissionList is fetchQuestionList's permission twin (V1
// /permission, 2.x /api/permission/request).
func (r opencodeStoreReader) fetchPermissionList(ctx context.Context) ([]*agent.PermissionRequest, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return fetchList(ctx, r.client, (&opencode.DialectV2{}).PermissionListPath(), opencode.ParseAskListV2, (&opencode.DialectV2{}).ParsePermissionListItem)
	}
	return fetchList(ctx, r.client, "/permission", unwrapBareItemList, (&opencode.Dialect{}).ParsePermissionListItem)
}

// SessionEventCounts is the sessionstate PresenceRederiver (design 0073
// §3.4, lane 1): the DURABLE harness event table's own counts for one
// session — TOOL-part events (the #2130 reaction class: every persisted
// tool call rides a typed part in its message) and assistant messages
// (the turn-boundary proxy: one completed assistant message per turn).
// The boot re-derivation anchors reaction_seq/turn_seq on these counts
// so ordinals stay valid across agentd restarts — never a process
// counter.
//
// Bounded by the CountMessages discipline (500/page × 40 pages); a
// page-budget exhaustion is an UNPROVEN count (error) — the caller
// keeps the row in the boot rule's unknown window, never a floor. Item
// decode is lenient (unknown part shapes count as non-tool — the
// count's failure direction is false-low, which suppresses reaction to
// the heartbeat floor: the safe direction, §5).
//
// #2238: the pages walk the construction-pinned generation arm — V1's
// X-Next-Cursor pages byte-identically, or the 2.x body-cursored typed
// union (assistant items carry their parts in content[]; one assistant
// item per turn, tool content parts per call — the same counts the V1
// walk derives, from the 2.x store's own shape).
func (r opencodeStoreReader) SessionEventCounts(ctx context.Context, sessionID string) (toolParts, assistantMessages int64, err error) {
	cursor := ""
	for page := 0; page < messageEvidencePageBudget; page++ {
		items, next, ferr := r.fetchMessageEvidencePage(ctx, sessionID, cursor)
		if ferr != nil {
			return 0, 0, ferr
		}
		for _, m := range items {
			if m.Kind == "assistant" {
				assistantMessages++
			}
			for _, p := range m.Parts {
				if p == "tool" {
					toolParts++
				}
			}
		}
		if next == "" {
			return toolParts, assistantMessages, nil
		}
		cursor = next
	}
	return 0, 0, fmt.Errorf("presence recount page budget exhausted for session %s — count unproven", sessionID)
}

// messageEvidenceItem is one message row in the evidence walk's
// generation-neutral shape: the store id, the item's kind word (V1's
// info.role / the 2.x top-level type — "assistant", "user", …), the
// part type words (V1's top-level parts[] / the assistant item's
// content[] on 2.x), and the assistant row's turn-finish value (V1's
// info.finish / the 2.x top-level finish — the #1732 discriminator:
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
// history through the construction-pinned generation arm:
//
//   - V1: GET /session/{id}/message?limit=N[&before=<cursor>] — the
//     bare array of {info:{id,role,finish}, parts:[{type}]} rows, the
//     next cursor in the X-Next-Cursor response header (the wire
//     byte-identical to the pre-port walk).
//
//   - 2.x: GET /api/session/{id}/message?limit=N[&cursor=<opaque>] —
//     the {data:[items], cursor:{next}} envelope, the typed union rows
//     (top-level id + type + finish; the assistant items' content[]
//     parts), the next cursor from the BODY (the header is gone). The
//     path rides DialectV2's SessionMessagePath (never a hand-rolled
//     literal).
//
// The failure philosophy is the leg-10 discipline on BOTH arms: a
// transport failure, a non-2xx status, or a corrupted 200 body is an
// ERROR (indeterminate — never a phantom absence/low count), and the
// decode is strict with the same 8 MiB page bound.
func (r opencodeStoreReader) fetchMessageEvidencePage(ctx context.Context, sessionID, cursor string) ([]messageEvidenceItem, string, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return r.fetchMessageEvidencePageV2(ctx, sessionID, cursor)
	}
	path := "/session/" + sessionID + "/message?limit=" + strconv.Itoa(messageEvidencePageSize)
	if cursor != "" {
		path += "&before=" + url.QueryEscape(cursor)
	}
	resp, err := r.client.doRequest(ctx, path)
	if err != nil {
		return nil, "", fmt.Errorf("message evidence GET %s: %w", path, err)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, "", fmt.Errorf("message evidence GET %s: status %d", path, resp.StatusCode)
	}
	var msgs []struct {
		Info struct {
			ID     string `json:"id"`
			Role   string `json:"role"`
			Finish string `json:"finish"`
		} `json:"info"`
		Parts []struct {
			Type string `json:"type"`
		} `json:"parts"`
	}
	decodeErr := decodeStrict(io.LimitReader(resp.Body, 8<<20), &msgs)
	next := resp.Header.Get("X-Next-Cursor")
	_ = resp.Body.Close()
	if decodeErr != nil {
		return nil, "", fmt.Errorf("message evidence GET %s: decode: %w", path, decodeErr)
	}
	items := make([]messageEvidenceItem, 0, len(msgs))
	for _, m := range msgs {
		it := messageEvidenceItem{ID: m.Info.ID, Kind: m.Info.Role, Finish: m.Info.Finish}
		for _, p := range m.Parts {
			it.Parts = append(it.Parts, p.Type)
		}
		items = append(items, it)
	}
	return items, next, nil
}

// fetchMessageEvidencePageV2 is fetchMessageEvidencePage's 2.x arm:
// the body-cursored typed-union page (route + envelope from the seam's
// DialectV2, the shapes per the pinned 2.4.5 spec — Session.Message.
// Info's union: top-level id + type + finish, the assistant content[]
// parts). A null/absent cursor.next is the exhaustion verdict ("" — absence
// proven / count complete), mirroring V1's empty X-Next-Cursor.
func (r opencodeStoreReader) fetchMessageEvidencePageV2(ctx context.Context, sessionID, cursor string) ([]messageEvidenceItem, string, error) {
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
// phantom-empty pending-inputs verdict. unwrap decodes the list body into
// its raw items — the generation arm (V1's bare array; the 2.x {data}
// envelope via opencode.ParseAskListV2).
func fetchList[T any](ctx context.Context, client *OpenCodeClient, path string, unwrap func([]byte) ([]json.RawMessage, error), parse func(json.RawMessage) (T, error)) ([]T, error) {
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
	items, uerr := unwrap(raw)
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

// unwrapBareItemList is the V1 list-body shape: a bare JSON array of
// items (the /question + /permission lists).
func unwrapBareItemList(body []byte) ([]json.RawMessage, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// Message-evidence paging bounds (#1311): the V1 list is newest-first with
// X-Next-Cursor pagination. 50/page × 40 pages = 2000 messages — a stranded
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
	// #2238: the fold's construction-time generation dispatch — ONE
	// bounded /api/info read resolving the ask surface's arm (the V1
	// routes byte-identical; the 2.x forms/permission arms when the
	// harness proves 2.x). An indefinite read (the harness is not yet
	// up — the supervisor spawns opencode after this wiring) leaves the
	// V1 arm serving with the ask surfaces re-resolving on their next
	// read, so the verdict converges exactly when the boot reseed's
	// retry loop does (opencode answering) — one pin per process, never
	// a wire probe on a hot path after the first definitive read.
	askGen := newOCAskGeneration(client)
	// The construction-time warm-up has no caller ctx — one bounded
	// probe off Background (contextcheck-sanctioned: this function has
	// no ctx to thread); the latch re-probes on the first ask read.
	_ = askGen.v2(context.Background())
	actor, supportedActions := opencodeActionSurface(client, password)
	if a, ok := actor.(opencodeActor); ok {
		// The shared pin: the store's ask lists and the actor's replies
		// dispatch on ONE verdict (the same harness). The surface keeps
		// its signature (its own tests construct the actor bare — nil
		// gen serves the V1 arm there).
		a.gen = askGen
		actor = a
	}
	// The provider-429 notice publisher (2026-12-13 incident): the
	// admitter's retry-notice sink fans out through the authority's
	// PublishNotice, installed after the authority exists (late-bound,
	// the pi seam's posture).
	var notice429 func(sessionID string, p *abiv1.Part)
	cfg := sessionstate.Config{
		PlatformDir: platformDirFromEnv(),
		Parser:      &opencode.ABITranslator{},
		Store:       opencodeStoreReader{client: client, gen: askGen},
		Admitter: opencodeAdmitter{password: password, client: client, gen: askGen,
			notice429: func(sessionID string, p *abiv1.Part) {
				if notice429 != nil {
					notice429(sessionID, p)
				}
			}},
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
	// The provider-429 notice publisher now that the authority exists:
	// every bounded retry's wait lands as a live part frame on the
	// session surface (the pi seam's mirror).
	notice429 = a.PublishNotice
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

// opencodeAdmitter is the US-69.7 admission seam implementation: POST the
// V2 prompt endpoint on the pod's opencode (localhost :4096, §D1 Basic
// credential). Delivery mode "steer" — the TUI's send semantics (#1288):
// admit-and-run-now, synchronous messageID, turn events flow on the
// session stream for promotion correlation (M2).
//
// History: this seam shipped with delivery:"queue" (0052 semantics:
// durable admission, drains on idle/wake) — but the pinned opencode
// 1.18.10 never drains that queue (#755, "messages vanished"; the API's
// adapter path abandoned queue for the same reason). The #1288 incident
// ran on queue-mode admission racing opencode restarts. Steer is what
// the TUI uses; the contract goldens (client_v2_contract_test) pin its
// prompt.admitted/prompted events.
//
// Generation dispatch (the 2026-12-11 delivery incident): the V1 arm
// below is byte-identical to the pre-port wire; on a 2.x server the
// admission rides the 2.x inbox prompt — the flat body {text, delivery,
// id} whose client-supplied id IS the entry-derived dedupe key (spike
// §8: the inbox is idempotent by id; live-verified 2026-12-11 on the
// 2.4.5 pod: same-id re-POST returns the existing exchange, no second
// user message — the V1 keyed-upsert semantics preserved). gen/client
// are the store reader's twin: the shared construction pin, never a
// per-call probe; nil gen (bare test constructions) serves the V1 arm.
type opencodeAdmitter struct {
	password string
	client   *OpenCodeClient
	gen      *ocAskGeneration
	// notice429 (provider-429 retry visibility, 2026-12-13 incident):
	// the late-bound publisher each retry notice fans out to — the
	// authority's PublishNotice, installed by the wiring after the
	// authority exists. Nil = unwired — the retry still runs, the
	// notice is dropped (inert, never blocking).
	notice429 func(sessionID string, p *abiv1.Part)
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

// Admit is the V1 prompt POST. since (the row's ledger stamp) is
// unused here: the pinned opencode's keyed upsert (messageID) IS the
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
	// #1313: V1 message path, not V2 steer. The V2 prompt endpoint's
	// session runner does NOT include MCP tools in the model's function
	// definitions on opencode 1.18.15 (proven with controlled variables:
	// same session, same wording — steer → "no MCP tools", V1 → all
	// present). The TUI calls the session runner directly with the full
	// tool registry; V1 is the HTTP surface that matches. The V2 path
	// also strips model overrides (#1292b above). The ledger, admission
	// retry, dedup, and promotion correlation all stay — only the final
	// POST to opencode changes.
	// S2 (#1315): messageID is the entry-derived dedupe key — the pinned
	// harness validates the msg-prefix, uses it verbatim as the user
	// message's store ID, and upserts on collision (G1-verified live on
	// 1.18.15: same-ID re-POST returns the existing exchange, no second
	// user message). Idempotency belongs at the write.
	// 2.x arm (the 2026-12-11 delivery incident): on a 2.x server the
	// V1 message route is DELETED (405) — every admission failed with
	// "admission exhausted retries" while the 2.x prompt route answered.
	// The 2.x arm carries the SAME keyed idempotence (the inbox's
	// client-supplied id, upsert on collision — live-verified) and the
	// #1313 MCP-tools concern is a 1.18.15 measurement: on 2.x the
	// session runner is the only send surface (the TUI's own), MCP
	// connected (live-verified via /api/mcp).
	if o.gen != nil && o.gen.v2(ctx) {
		return o.admitV2(ctx, sessionID, messageID, text)
	}
	body := map[string]any{
		"messageID": messageID,
		"parts":     []map[string]any{{"type": "text", "text": text}},
	}
	// The provider-429 first line of defense (2026-12-13 incident,
	// tsk-regal-rodeo-pricks): the V1 POST returns the assistant message
	// SYNCHRONOUSLY, so the admission's own response carries the
	// provider failure (the message-level error object, the verbatim
	// gateway text). A 429 whose verbatim text carries retry semantics
	// is waited out (the instructed interval; bounded backoff when none
	// parses) and the IDENTICAL body re-POSTed — same messageID: the
	// pinned harness's keyed upsert makes the re-POST idempotent (the
	// G1-verified same-ID semantics above), so the same request is
	// retried with NO duplicate user message, NO new delivery key, NO
	// charter re-entry. Quota 429s (no retry semantics — waiting cannot
	// help) fail fast; exhaustion fails the admission loudly with the
	// last verbatim error + attempts made, the structured failed turn
	// already riding the store for the sibling story's surfacing.
	// Each retry emits the normalized notice part through the
	// late-bound publisher (the authority's PublishNotice) — the wait
	// is visible and intentional on the session surface, never a hang.
	policy := o.policy429
	if policy == nil {
		policy = agent.Default429Policy()
	}
	max := policy.MaxAttempts
	if max < 1 {
		max = 1 // the disable lever: a single attempt, every 429 fails fast
	}
	var (
		admitted ocAdmitMessage
		postErr  error
	)
	for attempt := 1; ; attempt++ {
		admitted, postErr = o.postAdmitMessage(ctx, sessionID, body)
		if postErr != nil {
			return "", postErr // harness-level failure: not a 429 — the ladder owns it
		}
		if admitted.Error == nil {
			break
		}
		verdict, is429 := agent.ClassifyProvider429(admitted.Error.Message)
		if !is429 || !verdict.Retryable {
			break // non-429, or the quota class: fail fast — the failed turn is in the store
		}
		if attempt >= max {
			return "", fmt.Errorf("admit: %s", agent.ExhaustedText(admitted.Error.Message, attempt))
		}
		delay := verdict.Delay
		if verdict.UseBackoff {
			delay = policy.BackoffStep(attempt)
		}
		// The instructed-wait cap BEFORE the notice and the wait: the
		// notice says the wait the loop will ACTUALLY take (one honest
		// wait, one honest notice — the same discipline as
		// SendWith429Retry).
		delay = policy.BoundWait(delay)
		if o.notice429 != nil {
			o.notice429(sessionID, agent.NoticePartABI(attempt, max, delay, admitted.Error.Message))
		}
		if delay > 0 {
			if werr := policy.Wait(ctx, delay); werr != nil {
				return "", fmt.Errorf("admit: retry wait aborted: %w", werr)
			}
		}
	}
	return admitted.Info.ID, nil
}

// Admission429Budget reports the retry loop's worst-case wait reserve
// (the sessionstate.Admission429Budgeter seam): the delivery driver
// widens the DEFAULT admission budget by it so an instructed wait (the
// incident's "Try again in 300 seconds") fits INSIDE the admission's
// deadline instead of dying mid-wait and re-driving the ladder into
// the same truncation (PR #2314 review r3).
func (o opencodeAdmitter) Admission429Budget() time.Duration {
	return agent.Effective429Policy(o.policy429).WorstCaseWaitBudget()
}

// ocAdmitMessage is the V1 admission POST's full response shape: the
// assistant message envelope the ledger's promotion correlation keys
// on, plus the message-level provider error the 429 classifier reads
// (the verbatim gateway text; nil on success).
type ocAdmitMessage struct {
	Info struct {
		ID string `json:"id"`
	} `json:"info"`
	Error *session.Error `json:"error"`
}

// postAdmitMessage issues the V1 admission POST and decodes the FULL
// response message (the admitter's transport discipline — its own
// Basic-auth POST, not the adapter's).
func (o opencodeAdmitter) postAdmitMessage(ctx context.Context, sessionID string, body map[string]any) (ocAdmitMessage, error) {
	var out ocAdmitMessage
	b, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	url := fmt.Sprintf("%s/session/%s/message", getAgentAddr(), sessionID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return out, err
	}
	req.SetBasicAuth("opencode", o.password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return out, fmt.Errorf("admit: status %d: %s", resp.StatusCode, string(errBody))
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &out); err != nil {
		return out, err
	}
	return out, nil
}

// admitV2 is the admission's 2.x arm (the 2026-12-11 delivery incident):
// POST the 2.x inbox prompt (DialectV2's route, the resumeTurnV2 wire)
// with the FLAT body {text, delivery:"queue", id} — the
// entry-derived messageID IS the inbox id, so the keyed upsert the V1
// arm's messageID field provided is preserved (spike §8: the inbox is
// idempotent by id — same-id re-POST returns the existing exchange, no
// second user message; live-verified on the 2.4.5 pod 2026-12-11).
// Queue delivery is the V1 message POST's admit-and-schedule semantics
// (spike §9.3, ResumeTurn's own ruling): a prompt fired while a turn
// runs lands queued at the boundary, never steering the running turn.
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
// interrupt verb through the opencode actor seam (V1 abort — the only
// interrupt route on pinned versions ≥ 1.18.10, regression-pinned by
// the US-69.9 surface). The restart path holds this seam and learns
// nothing about opencode wire shapes (Rule 12). I7 by construction:
// the abort mutates turn state only, never ledger/entry state.
func newSessionInterrupter(password string) sessionInterrupter {
	// #2285 review r2: construct the seam client PER CALL, inside the
	// closure (the seamV2() discipline, sessionstate_wiring.go's own
	// note: "Constructed per call so the generation latch converges
	// (the boot-window value is never frozen here)"). The construction
	// sites (main.go:374, sidecar_mode.go:228) run during the boot
	// window — BEFORE the opencode child answers /api/info — so a
	// client captured at closure-construction time is built with
	// WithServerGeneration(false): the unresolved V1 verdict is pinned
	// v2ServerKnown for the process lifetime and Client.Abort keeps
	// POSTing the deleted V1 abort route (405, probed) even after the
	// latch resolves to 2.x. Per call, the fresh construction re-reads
	// the latch and converges with it. The #1342 force-path interrupt
	// (the session-aware restart's force leg, the relay kill, the
	// wedge restart) gains the 2.x interrupt route on every 2.4.5 pod.
	// I7 by construction: the interrupt mutates turn state only,
	// never ledger/entry state.
	return func(ctx context.Context, sessionID string) error {
		return seamClientWithPassword(password).Abort(ctx, sessionID)
	}
}

// --- US-69.9: the typed-actions seam (design 0055 M1 op 5) ---------------
//
// isQuestionID / isPermissionID discriminate the harness's prefixed
// request-ID namespaces (que_/per_) — the endpoints prefix-validate and
// a cross-kind post is a 400 Params error, never a 404 (captured live,
// 4a r6). Both helpers live HERE: this file is the opencode seam.
func isQuestionID(id string) bool   { return strings.HasPrefix(id, "que_") }
func isPermissionID(id string) bool { return strings.HasPrefix(id, "per_") }

// opencodeActor implements sessionstate.Actor: the frozen-union verbs
// against the pod's opencode (localhost :4096, §D1 Basic credential — the
// admitter's transport discipline). Route selection is measured fact, not
// assumption: the regression-pinned routes (V1 abort, V2 model, V1
// question/permission reply, the #1372 sessions verbs, and — #2145 — V1
// summarize for compact) are declared unconditionally; the one unpinned
// V2 route (switchAgent) is boot-probed — the 1.18.10 V2-interrupt
// removal is the precedent for never trusting route presence across
// pinned versions.

// opencodeActionSurface probes the unpinned switchAgent route and
// returns the actor plus the capability declaration the boot report
// carries.
func opencodeActionSurface(client *OpenCodeClient, password string) (sessionstate.Actor, []abiv1.ActionType) {
	actions := []abiv1.ActionType{
		abiv1.ActionType_ACTION_TYPE_INTERRUPT,
		abiv1.ActionType_ACTION_TYPE_SWITCH_MODEL,
		abiv1.ActionType_ACTION_TYPE_ANSWER_QUESTION,
		// #1372 (S1 completion): the sessions-cluster verbs. Declared
		// unconditionally — their harness routes are the production
		// adapter path's own V1 routes (POST /session, POST
		// /session/:id/message, DELETE /session/:id, PATCH /session/:id),
		// the same regression-pinned confidence class as the trio above;
		// the boot probe below stays for the unpinned V2 routes only.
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
	// gen is the fold's construction-pinned generation verdict (#2238):
	// the AnswerQuestion arm's route + body shapes — V1's question/
	// permission routes byte-identical, or the 2.x forms + permission
	// decision routes. nil (the actor surface's own tests) serves the
	// V1 arm.
	gen *ocAskGeneration
}

func (o opencodeActor) Act(ctx context.Context, sessionID string, req *abiv1.ActionRequest) (*abiv1.ActionResult, error) {
	switch a := req.GetAction().(type) {
	case *abiv1.ActionRequest_Interrupt:
		// 2.x: the V1 abort route is DELETED (the incident's 405 class) —
		// the seam's Abort is the ported, pinned dispatch (interrupt on
		// 2.x, abort on 1.x). Constructed per call so the generation
		// latch converges (the boot-window value is never frozen here).
		if o.gen != nil && o.gen.v2(ctx) {
			if err := o.seamV2().Abort(ctx, sessionID); err != nil {
				return nil, seamErrToConnect(err)
			}
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{}}}, nil
		}
		// V1 abort: the only interrupt route on pinned versions ≥ 1.18.10
		// (V2 interrupt was removed upstream — e2e regression-pinned).
		// I7: non-destructive by construction — this aborts the harness
		// turn only; ledger/entry states are never touched here.
		if _, err := o.post(ctx, "/session/"+sessionID+"/abort", map[string]any{}, nil); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Interrupt{Interrupt: &abiv1.InterruptResult{}}}, nil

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
		ans := a.AnswerQuestion
		// #2238: the generation arm. The 2.x arm (forms + the
		// permission decision key) is construction-pinned — never a
		// per-call probe; the V1 body below stays byte-identical (the
		// dual-stack rule: a 1.x fleet's reply wire is unchanged).
		if o.gen != nil && o.gen.v2(ctx) {
			return o.answerQuestionV2(ctx, sessionID, ans)
		}
		// The reply form (#1302 contract delta) carries the permission
		// vocabulary directly — route straight to the permission reply
		// endpoint, no question-first probe, no lossy option encoding.
		// 4a D1: reply="reject" on a question id is the DISMISS exit —
		// question-reject for que_ ids (its 404 is the absence signal
		// for the fold); permission reply for per_ ids. No cross-kind
		// fallback (the harness prefix-validates: cross-kind posts are
		// 400 Params, never 404).
		// 4a D2: the optional message rides the permission reply body
		// (deny feedback the raw passthrough carried).
		if ans.GetReply() != "" {
			// r6: the harness PREFIX-VALIDATES request IDs — a que_-id
			// posted to a permission endpoint (or the reverse) is a 400
			// Params error, never a 404 (captured in
			// ask_terminal_states_1_18_15.json cross_prefix_contract).
			// Cross-kind fallbacks are therefore forbidden; the 404 from
			// the ask's OWN kind is the absence signal the authority's
			// resolve-by-absence consumes.
			if ans.GetReply() == "reject" {
				if isQuestionID(ans.GetInputId()) {
					// The dismiss exit on a question: question-reject
					// only; 404 → the typed NotFound surfaces for the
					// fold (the ask is gone — exactly S6).
					if _, err := o.post(ctx, "/question/"+ans.GetInputId()+"/reject", map[string]any{}, nil); err != nil {
						return nil, err
					}
					return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}}}, nil
				}
				body := map[string]any{"reply": "reject"}
				if ans.GetMessage() != "" {
					body["message"] = ans.GetMessage()
				}
				if _, err := o.post(ctx, "/permission/"+ans.GetInputId()+"/reply", body, nil); err != nil {
					return nil, err
				}
				return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}}}, nil
			}
			if isQuestionID(ans.GetInputId()) {
				// A non-reject reply vocabulary on a question id is a
				// malformed ask — surface it loudly (the frontend only
				// sends reply for permissions).
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("answer_question reply vocabulary is permission-only; input %s is a question (use option_ids/custom_text)", ans.GetInputId()))
			}
			body := map[string]any{"reply": ans.GetReply()}
			if ans.GetMessage() != "" {
				body["message"] = ans.GetMessage()
			}
			if _, err := o.post(ctx, "/permission/"+ans.GetInputId()+"/reply", body, nil); err != nil {
				return nil, err
			}
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}}}, nil
		}
		// opencode's unified reply contract (worklog 0069 live capture +
		// the frontend's input client): questions take {"answers": [[..]]}
		// (one array per question: selected labels and/or free text);
		// permissions take {"reply": "once"|"always"|"reject"} — 404 on
		// the question route means the input is a permission.
		options := append([]string{}, ans.GetOptionIds()...)
		if ans.GetCustomText() != "" {
			options = append(options, ans.GetCustomText())
		}
		// r6: prefix-aware — a que_ id answers the question endpoint only
		// (its 404 is the absence signal for the fold); a per_ id goes
		// straight to the permission reply. Unknown prefixes keep the
		// legacy probe order (agent-agnostic callers).
		if isPermissionID(ans.GetInputId()) {
			reply := "once"
			if len(options) > 0 {
				reply = options[0] // "once"|"always"|"reject" ride the same field
			}
			if _, err := o.post(ctx, "/permission/"+ans.GetInputId()+"/reply", map[string]any{"reply": reply}, nil); err != nil {
				return nil, err
			}
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}}}, nil
		}
		code, err := o.post(ctx, "/question/"+ans.GetInputId()+"/reply", map[string]any{"answers": [][]string{options}}, nil)
		if code == http.StatusNotFound && !isQuestionID(ans.GetInputId()) {
			reply := "once"
			if len(options) > 0 {
				reply = options[0]
			}
			if _, err := o.post(ctx, "/permission/"+ans.GetInputId()+"/reply", map[string]any{"reply": reply}, nil); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_AnswerQuestion{AnswerQuestion: &abiv1.AnswerInputResult{InputId: ans.GetInputId()}}}, nil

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
		// 2.x arm: the V1 POST /session route is deleted (405) — the
		// seam's SessionCreateV2 (validated shape, the ported verb).
		// The created row comes back id-first; the ABI session is the
		// thin shape (id + requested title + idle) — the full row rides
		// the session list.
		if o.gen != nil && o.gen.v2(ctx) {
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
		}
		// #1372: the adapter path's own create wire — POST /session with
		// the optional title (empty object when absent). The response
		// round-trips through the SAME exported translator the adapter
		// uses, then converts to the ABI result shape.
		body := map[string]any{}
		if a.CreateSession.GetTitle() != "" {
			body["title"] = a.CreateSession.GetTitle()
		}
		_, raw, err := o.do(ctx, http.MethodPost, "/session", body, nil)
		if err != nil {
			return nil, err
		}
		s, perr := opencode.ParseSessionWire(raw, "")
		if perr != nil {
			return nil, connect.NewError(connect.CodeInternal, perr)
		}
		// #2470 user-session variant: the V1 arm registers at the mint
		// exactly like the 2.x arm above (one seam, both generations).
		if _, ok := registerFreshSessionAtMint(ctx, s.ID); !ok {
			log.Warn("opencode actor: create-session mint registration degraded (session still created)",
				zap.String("session", s.ID))
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_CreateSession{
			CreateSession: &abiv1.CreateSessionResult{Session: sessionToABI(s)},
		}}, nil

	case *abiv1.ActionRequest_Send:
		sa := a.Send
		// 2.x arm (the 2026-12-11 delivery incident): the V1 message
		// route is deleted (405) — the sync-send translation is the
		// ported seam contract (prompt + the bounded await of the turn's
		// terminal exchange, loopback_v2.go). The result is the FLAT 2.x
		// translation (id + text + model): the full part stream lives on
		// the SSE plane either generation.
		if o.gen != nil && o.gen.v2(ctx) {
			// The model selector obeys the SAME expressibility discipline
			// as the V1 arm's MessageModelOverrideWire (the API-side
			// extractPromptModel contract: "a bad selector should degrade
			// to default-model routing, not reject the user's message"):
			// expressible → providerID/modelID (the 2.x session-model
			// route's string form); unexpressible shapes (bare flat ids,
			// empty tails — the shapes SplitModelRef rejects before any
			// wire call) → "" → the session default applies, exactly as
			// the V1 arm omits the field. The prior raw derivation
			// (m.GetId(), provider+"/"+id) 502'd the whole send on the
			// shapes V1 silently degraded (review r1).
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
		}
		// #1372: the synchronous send wire — the adapter's V1 message
		// route, parts + the per-prompt model OBJECT form (the shared
		// MessageModelOverrideWire seam; the differ enrichment stays
		// dead in production on both paths — WithFileDiffProducer has
		// zero production callers).
		body := map[string]any{
			"parts": []map[string]any{{"type": "text", "text": withDiskNotice(sa.GetText())}},
		}
		if wire, ok := opencode.MessageModelOverrideWire(modelRefFromABI(sa.GetModel())); ok {
			body["model"] = wire
		}
		_, raw, err := o.do(ctx, http.MethodPost, "/session/"+sessionID+"/message", body, nil)
		if err != nil {
			return nil, err
		}
		msg, _, perr := opencode.ParseMessageWire(raw)
		if perr != nil {
			return nil, connect.NewError(connect.CodeInternal, perr)
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_Send{
			Send: &abiv1.SendResult{Message: messageToABI(&msg)},
		}}, nil

	case *abiv1.ActionRequest_DeleteSession:
		// 2.x arm: the V1 DELETE /session/:id route is deleted — the
		// seam's SessionDeleteV2 (204 on hit; the typed 404 an
		// idempotent miss per the #2176 rule).
		if o.gen != nil && o.gen.v2(ctx) {
			if err := o.seamV2().SessionDelete(ctx, sessionID); err != nil {
				return nil, seamErrToConnect(err)
			}
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_DeleteSession{
				DeleteSession: &abiv1.DeleteSessionResult{},
			}}, nil
		}
		if _, _, err := o.do(ctx, http.MethodDelete, "/session/"+sessionID, nil, nil); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_DeleteSession{
			DeleteSession: &abiv1.DeleteSessionResult{},
		}}, nil

	case *abiv1.ActionRequest_RenameSession:
		// 2.x arm: the V1 PATCH /session/:id route is deleted — the
		// seam's SessionRenameV2 (PATCH /api/session/:id {title} → 204).
		if o.gen != nil && o.gen.v2(ctx) {
			if err := o.seamV2().SessionRename(ctx, sessionID, a.RenameSession.GetTitle()); err != nil {
				return nil, seamErrToConnect(err)
			}
			return &abiv1.ActionResult{Result: &abiv1.ActionResult_RenameSession{
				RenameSession: &abiv1.RenameSessionResult{},
			}}, nil
		}
		// PATCH, not POST: the pinned agent accepts POST /session/{id}
		// with 200 but IGNORES the body (the adapter comment's
		// silent-rename finding, 2026-09-13).
		if _, _, err := o.do(ctx, http.MethodPatch, "/session/"+sessionID,
			map[string]any{"title": a.RenameSession.GetTitle()}, nil); err != nil {
			return nil, err
		}
		return &abiv1.ActionResult{Result: &abiv1.ActionResult_RenameSession{
			RenameSession: &abiv1.RenameSessionResult{},
		}}, nil

	default:
		return nil, fmt.Errorf("opencodeActor: unhandled action %T", a)
	}
}

// answerQuestionV2 is the AnswerQuestion arm's 2.x generation (#2238):
// questions are FORMS (frm_ ids, session-scoped reply/cancel routes,
// {answer: {fieldKey: value}} bodies) and permission replies carry the
// renamed decision key — the routes and body shapes come from the seam
// (DialectV2's path methods + ask_v2.go's builders). The semantics
// mirror the V1 arm's, verbatim: reject on a question-kind id is the
// DISMISS exit (the form-cancel route; its 404 is the absence signal
// the fold's resolve-by-absence consumes), reject on a permission id is
// the deny forward (the #2127 deny bound rides this arm), the reply
// vocabulary is permission-only (a non-reject reply on a question-kind
// id is the loud InvalidArgument), and the options arm answers the
// question-kind route first with the permission-kind fallback for
// unprefixed ids (the legacy probe order, on the 2.x routes). The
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
				// ask is gone — exactly the V1 que_ arm's S6 contract).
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
			// ask — surface it loudly (the V1 arm's twin verdict,
			// verbatim).
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("answer_question reply vocabulary is permission-only; input %s is a question (use option_ids/custom_text)", id))
		}
		if _, err := o.post(ctx, d2.PermissionReplyPath(sessionID, id), opencode.PermissionReplyBodyV2(ans.GetReply(), ans.GetMessage()), nil); err != nil {
			return nil, err
		}
		return result, nil
	}
	// The options arm: selected labels and/or free text — the same list
	// V1's {answers: [options]} carried.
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
	// UNPREFIXED ids fall back to the permission reply — the V1 arm's
	// legacy probe order, on the 2.x routes.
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

// seamV2 routes one action's V2 arm through the ONE harness-selection
// point (seam_client.go — the mcp_seam_selection pin's rule: no call
// site constructs a harness client itself): the port's verbs
// (send/create/rename/delete/abort) with their own pinned dispatch.
// Per-call construction — the process generation latch is read fresh,
// so the boot window never freezes a V1 verdict here.
func (o opencodeActor) seamV2() agent.SeamClient {
	return seamClientWithPassword(o.password)
}

// seamErrToConnect maps the seam client's error family onto the Act
// op's connect codes — the typed not-found verdict surfaces NotFound
// (the V1 arms' status mapping), everything else Internal with the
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
// stream, cost, and time ride the session's SSE plane either
// generation — this is the response envelope, not the transcript.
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
// empty. The construction-pinned generation arm selects the route,
// body shape, and parser (V1 bare-array, 2.x enveloped).
func (r opencodeStoreReader) fetchQuestionListStrict(ctx context.Context) ([]*agent.QuestionRequest, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return fetchListStrict(ctx, r.client, (&opencode.DialectV2{}).FormListPath(), opencode.ParseAskListV2, (&opencode.DialectV2{}).ParseQuestionListItem)
	}
	return fetchListStrict(ctx, r.client, "/question", unwrapBareItemList, (&opencode.Dialect{}).ParseQuestionListItem)
}

// fetchPermissionListStrict is fetchQuestionListStrict's permission
// twin (V1 /permission, 2.x /api/permission/request).
func (r opencodeStoreReader) fetchPermissionListStrict(ctx context.Context) ([]*agent.PermissionRequest, error) {
	if r.gen != nil && r.gen.v2(ctx) {
		return fetchListStrict(ctx, r.client, (&opencode.DialectV2{}).PermissionListPath(), opencode.ParseAskListV2, (&opencode.DialectV2{}).ParsePermissionListItem)
	}
	return fetchListStrict(ctx, r.client, "/permission", unwrapBareItemList, (&opencode.Dialect{}).ParsePermissionListItem)
}

// fetchListStrict is fetchList with lease semantics: every failure mode
// (transport, non-2xx, malformed body, item parse) is an error — the
// caller must treat the list as indeterminate, never empty. unwrap
// decodes the list body's generation shape (V1 bare array; 2.x {data}
// envelope).
func fetchListStrict[T any](ctx context.Context, client *OpenCodeClient, path string, unwrap func([]byte) ([]json.RawMessage, error), parse func(json.RawMessage) (T, error)) ([]T, error) {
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
	items, uerr := unwrap(raw)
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
