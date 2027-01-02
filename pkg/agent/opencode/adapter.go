// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/wire"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode/filediff"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ErrPendingUnavailable is returned by ListPending when the agent's
// pending-input endpoints could not be queried (transport failure or a
// non-success response other than 404-not-implemented). Callers MUST treat
// this as "pending set unknown" — never as an authoritative empty. The SSE
// input snapshot maps it to snapshot_ok:false so a failed fetch cannot
// commit an empty pending set over live prompts (PR #852 review C1).
var ErrPendingUnavailable = errors.New("agent pending-input endpoints unavailable")

// Compile-time assertion: *Adapter satisfies agent.Adapter.
// AgentConfigWriter is NOT part of Adapter (see agent.Adapter doc:
// the two seams run in different processes — agentd owns the config
// writer, the API server owns the Adapter). US-65.4's proxy wiring
// holds an agent.Adapter; agentd's reload path holds an
// agent.AgentConfigWriter. The two never meet in one type.
var _ agent.Adapter = (*Adapter)(nil)

// Adapter implements agent.Adapter for the opencode runtime.
//
// Construction: NewAdapter(pw, ip, logger, opts...) resolves each
// call to the workspace's pod IP + password via the supplied
// resolvers, then delegates to the low-level *Client. The shared
// HTTP client pools connections across all workspaces.
//
// Translation: every method translates opencode's wire shapes to
// the platform contract via the pure functions in translate.go.
// The translator never sees an HTTP response — it gets bytes — so
// it is independently testable.
//
// Design 0049 §4.6: 16 methods. AgentConfigWriter is intentionally
// NOT implemented here — see the agent.Adapter doc comment for why
// (the two seams run in different processes with different
// filesystem capabilities).
//
// Credential methods (FormatProviderConfig, ValidateCredentials)
// delegate to the existing OpenCodeAgent (agent.AgentRuntime) to
// avoid behavior divergence. R3 from PR #714 review: duplication
// between Adapter and OpenCodeAgent was a maintenance hazard;
// delegation keeps one source of truth.
type Adapter struct {
	pw      PasswordResolver
	ip      PodIPResolver
	httpCli *http.Client
	logger  *zap.Logger
	port    int
	differ  *filediff.Producer // nil on the API side; set by agentd-side construction
	runtime *OpenCodeAgent     // delegates Type/ValidateCredentials/FormatProviderConfig
	// capsCache holds positive capability classifications per workspace
	// endpoint (see capabilities.go). sync.Map: written once per
	// workspace endpoint, read on every model-ref send.
	capsCache sync.Map
	// provider-429 first line of defense (2026-12-13 incident): the
	// bounded retry policy (nil = agent.Default429Policy() — env-resolved)
	// and the notice sink the retry loop emits each wait through (nil =
	// inert — the notice is logged, the retry proceeds). Both harness
	// legs share ONE policy type and ONE normalized notice shape
	// (agent.NoticePart) — the harness-agnostic contract.
	policy429 *agent.Provider429Policy
	notice429 agent.NoticeSink
	// The 2.x compaction pair's minted id, held per session between the
	// pair's frames (the #2412 evidence fix): the started frame carries
	// inputID, the ended frame carries only the summary (live-probed
	// 2026-12-18 on 2.4.5). The cursor lives at the ADAPTER lifetime,
	// never a subscription's — a re-subscribe mid-pair (the B6
	// reconnect class this repo builds suites around) must still stamp
	// the ended frame with the started frame's id, the one-pair-one-id
	// contract B5's pair-identity assertion pins. Entries pop when the
	// pair closes (or the ended frame carries its own id), so the map
	// never grows beyond the session's open pairs. The pi translator's
	// process-lifetime seq (pkg/agent/pi/client_events.go) is the
	// precedent.
	compactionMu      sync.Mutex
	compactionPairIDs map[string]string
}

// AdapterOption configures an Adapter at construction.
type AdapterOption func(*Adapter)

// WithAdapterHTTPClient injects a shared *http.Client so connections
// are pooled across all workspace calls. When unset, a tuned default
// is used (mirrors WorkspaceClient.newTunedHTTPClient).
func WithAdapterHTTPClient(hc *http.Client) AdapterOption {
	return func(a *Adapter) {
		if hc != nil {
			a.httpCli = hc
		}
	}
}

// With429Policy injects the provider-429 retry policy (tests inject a
// fake-clock policy; production construction leaves it unset for the
// env-resolved default).
func With429Policy(p *agent.Provider429Policy) AdapterOption {
	return func(a *Adapter) {
		if p != nil {
			a.policy429 = p
		}
	}
}

// With429NoticeSink wires the retry-notice surface: each bounded retry
// emits the normalized notice part (agent.NoticePart — the same shape
// the pi leg emits) through it, so the wait is visible and intentional
// on the session surface, never a hang.
func With429NoticeSink(sink agent.NoticeSink) AdapterOption {
	return func(a *Adapter) {
		a.notice429 = sink
	}
}

// WithFileDiffProducer wires a filediff.Producer so FileChange parts
// are produced from `git diff` on the workspace PVC. Required for
// GetHistory and Stream to emit FileChange parts; without it, patch
// parts are silently dropped (their file paths are still collected
// but no Patch text is produced). Used by the agentd-side
// construction; the API-side Adapter has no filesystem access to the
// PVC and skips this.
func WithFileDiffProducer(p *filediff.Producer) AdapterOption {
	return func(a *Adapter) { a.differ = p }
}

// WithAdapterPort overrides the agent port the Adapter connects to.
// Defaults to agentd.AgentPort (4096). Used by tests that bind a
// fake server to a random port; production callers never override.
func WithAdapterPort(port int) AdapterOption {
	return func(a *Adapter) { a.port = port }
}

// NewAdapter constructs an opencode Adapter that resolves workspace →
// podIP + password on each call. The httpCli is shared across all
// calls for connection pooling; port defaults to agentd.AgentPort.
func NewAdapter(pw PasswordResolver, ip PodIPResolver, logger *zap.Logger, opts ...AdapterOption) *Adapter {
	if logger == nil {
		logger = zap.NewNop()
	}
	a := &Adapter{
		pw:      pw,
		ip:      ip,
		httpCli: newTunedHTTPClient(),
		logger:  logger,
		port:    agentd.AgentPort,
		runtime: &OpenCodeAgent{},
	}
	for _, opt := range opts {
		opt(a)
	}
	return a
}

// resolve returns a low-level Client configured for the workspace's
// pod. Delegates to the shared resolveWorkspaceClient helper so the
// resolution logic (pod IP lookup, password lookup, baseURL
// construction) has one source of truth across WorkspaceClient and
// Adapter (PR #714 review R3: avoid two maintenance paths).
func (a *Adapter) resolve(ctx context.Context, userID, workspaceID string) (*Client, error) {
	return resolveWorkspaceClient(ctx, a.ip, a.pw, a.port, a.httpCli, a.logger, userID, workspaceID)
}

// --- Sessions ---

func (a *Adapter) CreateSession(ctx context.Context, userID, workspaceID, title string) (*session.Session, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// #1312 MCP startup race: the wait that rode the service's raw
	// create path now rides the seam (the raw-create story, #2255
	// lane) — bounded, best-effort, generation-correct route (see
	// adapter_mcpwait.go). A miss logs and proceeds: a degraded
	// session beats a hung one.
	if werr := a.waitForMCPServers(ctx, c); werr != nil {
		a.warnMCPNotReady(workspaceID, werr)
	}
	// The 2.x arm (adapter_v2.go) rides POST /api/session.
	return a.createSessionV2(ctx, c, workspaceID, title)
}

func (a *Adapter) GetSession(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.getSessionV2(ctx, c, workspaceID, sessionID)
}

func (a *Adapter) ListSessions(ctx context.Context, userID, workspaceID string) ([]session.Session, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// Walks the cursored GET /api/session pages.
	return a.listSessionsV2(ctx, c, workspaceID)
}

func (a *Adapter) RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	return a.renameSessionV2(ctx, c, sessionID, title)
}

func (a *Adapter) DeleteSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// DELETE /api/session/:id (the typed-idempotent 404 preserved).
	return a.deleteSessionV2(ctx, c, sessionID)
}

// --- Messaging ---

// modelOverride splits a contract ModelRef into opencode 1.18.10's
// per-prompt model wire form: the OBJECT {"modelID": ..., "providerID": ...}.
// Schema (packages/sdk/openapi.json @v1.18.10, POST /session/{id}/message):
// model is type object, properties modelID+providerID (both required
// strings), additionalProperties false — a "providerID/modelID" STRING fails
// schema decode ("Expected object | null, got string"): the 2026-08-17
// all-sessions-502 regression introduced by #909, where mocked tests
// asserted the string form and no real-schema validation existed.
// (PATCH /config is the exception — its Config.model IS a string; SetModel
// keeps the joined form.)
//
// Split rules (per #913 round-5, Provider-authoritative):
//   - Provider present: it is the routing providerID. An ID already
//     carrying that exact prefix is stripped of it (never "x/x/y"); a
//     slashed ID with a different first segment (the frontend double
//     form: advertised "vendor/model" + routing providerID) keeps the
//     full ID as modelID — the explicit Provider carries routing and the
//     vendor namespace is never treated as the provider.
//   - Provider absent: FIRST-segment split (opencode's own routing rule,
//     proven by the 2026-08-16 incident) — "a/b/c" routes via "a".
//   - Unexpressible shapes return ok=false and the caller omits the
//     field so the session default applies: bare flat IDs (opencode
//     parses them as provider-with-empty-model —
//     "ProviderModelNotFoundError: <bare>/."), and empty-tail forms
//     ("a/", "a/b/" — the incident's own parse shape; the trailing
//     slash leaves a degenerate empty modelID segment after any split).
func modelOverride(m *session.ModelRef) (modelID, providerID string, ok bool) {
	if m == nil || m.ID == "" {
		return "", "", false
	}
	if strings.HasSuffix(m.ID, "/") {
		// Empty-tail forms are unexpressible on EVERY branch: "prov/"
		// (matching provider) strips to "", "x/" with a non-matching
		// provider keeps the degenerate empty modelID, and the
		// provider-less split of "a/b/" yields modelID "b/". All must be
		// omitted so the session default applies.
		return "", "", false
	}
	if m.Provider != "" {
		tail := strings.TrimPrefix(m.ID, m.Provider+"/")
		if tail == "" {
			return "", "", false
		}
		return tail, m.Provider, true
	}
	if idx := strings.Index(m.ID, "/"); idx > 0 && idx < len(m.ID)-1 {
		return m.ID[idx+1:], m.ID[:idx], true
	}
	return "", "", false // bare flat
}

// MessageModelOverrideWire returns the per-prompt model OBJECT wire form
// for the message route ({"modelID","providerID"}), or ok=false when the
// ref is unexpressible there (the field must be omitted so the session
// default applies — same rules as modelOverride). Exported for the agentd
// actor seam (#1372): the Act send path builds the identical body.
func MessageModelOverrideWire(m *session.ModelRef) (wire map[string]string, ok bool) {
	mid, prov, expressible := modelOverride(m)
	if !expressible {
		return nil, false
	}
	return map[string]string{"modelID": mid, "providerID": prov}, true
}

func (a *Adapter) Send(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (*session.Message, error) {
	// Send is synchronous: the 2.x arm (adapter_v2.go) prompts the
	// inbox and awaits the turn's terminal exchange.
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.sendV2(ctx, c, sessionID, text, opts)
}

// SetSessionModel sets the session's default model via the V2 /model
// route. This is the ONLY model-selection mechanism under V2 delivery:
// the V2 prompt endpoint strips per-prompt model overrides entirely
// (verified live 2026-08-29: a prompt carrying model {id:"totally-bogus-
// model"} admitted cleanly and ran on the session default — the field is
// not in the endpoint's schema). The platform therefore applies a
// message's model selection to the SESSION before admission, matching
// the SPA's own UX (pick a model → session default changes).
func (a *Adapter) SetSessionModel(ctx context.Context, userID, workspaceID, sessionID string, m *session.ModelRef) error {
	// The no-op and rejected-ref verdicts PRECEDE the resolve: a no-op
	// set must not touch the wire at all, and since the generation
	// dispatch landed, resolution itself reads the pod (the ONE
	// /api/info probe) — a no-op that resolved first would hit the
	// agent just to decide it had nothing to say.
	if m == nil || m.ID == "" {
		return nil
	}
	mid, prov, ok := modelOverride(m)
	if !ok {
		return fmt.Errorf("session model for %s: unexpressible model ref", sessionID)
	}
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	c.setCapabilitySource(func(ctx context.Context, sid string) (Capabilities, error) {
		return a.adapterCapabilities(ctx, c, sid)
	})
	vc := &v2ModelSetter{c: c, mid: mid, prov: prov}
	return vc.set(ctx, sessionID)
}

// SessionModelRef is the DEDICATED model read (design 0077 §2.3): the
// EXISTING Client.SessionModelRef — the session row's model field (the
// apply's landing place) with the transcript attribution as the floor. NEVER
// GetSession: the 2.x row
// read deliberately leaves Session.Model nil (sessionFromInfoV2's
// anti-fabrication posture) and SessionSnapshot carries no model at
// all — this arm is the ONLY honest model read.
func (a *Adapter) SessionModelRef(ctx context.Context, userID, workspaceID, sessionID string) (*session.ModelRef, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.SessionModelRef(ctx, sessionID)
}

// v2ModelSetter carries the split ref through the capability-shaped
// serialization (adapter-scoped probe cache; id-key on the 1.18.15 floor).
type v2ModelSetter struct {
	c    *Client
	mid  string
	prov string
}

func (v *v2ModelSetter) set(ctx context.Context, sessionID string) error {
	wire, err := v.c.modelRefWireFor(ctx, sessionID, &V2ModelRef{ModelID: v.mid, ProviderID: v.prov})
	if err != nil {
		return err
	}
	return v.c.postModel(ctx, sessionID, wire)
}

func (a *Adapter) SendAsync(ctx context.Context, userID, workspaceID, sessionID, text string, opts session.SendOpts) (string, error) {
	// SendAsync uses opencode's prompt endpoint with delivery:queue
	// (Epic 63). The response is admit-and-schedule; we return the
	// admitted message ID so the caller can correlate via Stream.
	//
	// DEPRECATED for new callers (#755, #1959): the LIVE delivery path
	// is Send; the outbox delivers through the agentd ledger. The only
	// remaining caller is the pkg/agent/systemnotices pass-through. Do
	// NOT add new callers.
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return "", err
	}
	c.setCapabilitySource(func(ctx context.Context, sessionID string) (Capabilities, error) {
		return a.adapterCapabilities(ctx, c, sessionID)
	})
	delivery := V2DeliveryQueue
	if opts.Admission == session.AdmissionSteer {
		delivery = V2DeliverySteer
	}
	// The 2.x inbox has no per-prompt model: an expressible override is
	// refused loudly by PromptV2WithModel (set the session model first).
	var mo *V2ModelRef
	if mid, prov, ok := modelOverride(opts.Model); ok {
		mo = &V2ModelRef{ModelID: mid, ProviderID: prov}
	}
	resp, err := c.PromptV2WithModel(ctx, sessionID, text, delivery, mo)
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

func (a *Adapter) Abort(ctx context.Context, userID, workspaceID, sessionID string) error {
	// Abort rides POST /api/session/:id/interrupt (Client.Abort).
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	return c.Abort(ctx, sessionID)
}

// Release is the auto-archive's pod-side leg (#2265 M1, design 0076
// §3.5) — and for the opencode class there is NOTHING TO STOP: one
// multi-session HTTP server per workspace, sessions are records, and
// the platform archive marker already removes the session from every
// active surface (listings, claims, directive routes — the #1627
// contract). No-op success by contract (never a failed archive over
// a verb that has no work).
func (a *Adapter) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return nil
}

// GetHistory returns the full message list from the 2.x message store.
func (a *Adapter) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.historyFromV2Store(ctx, c, workspaceID, sessionID, 0)
}

// GetHistoryPage returns the NEWEST limit messages from the 2.x
// message store.
func (a *Adapter) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.historyFromV2Store(ctx, c, workspaceID, sessionID, limit)
}

// CountMessages returns the total message count (#1481 — the
// session_index rebuild's ground truth) by walking the 2.x cursored
// message store.
func (a *Adapter) CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return 0, err
	}
	return a.countMessagesV2(ctx, c, sessionID)
}

// repairOrphanedRunningTools is the #1342 transcript-repair path (owner
// triage front 3): a tool part stuck "running" in the harness's DURABLE
// store renders as an eternal spinner on every session load — the
// 2026-09-11 incident's user-visible symptom. A running part is live
// state; the only honest way one can exist in the durable transcript of
// a session with NO running turn is that the process which ran it died
// (harness restart, kill, crash) before writing terminal state. When the
// live session-status registry says this session has no running turn,
// every running tool part in the served page is closed as
// error/`ToolAbortReasonHarnessRestart` — repairing already-orphaned
// parts at read time without writing the harness's store.
//
// Failure semantics are STRICT (the #1310 lesson): any status-fetch
// error leaves the transcript untouched — a transport failure must
// never read as "idle" and falsely abort a live tool. Unknown status
// values are treated as possibly-busy (no repair) for the same reason.
// The registry is `GET /session/status` — the same live-truth source
// agentd's drain gate trusts.
func repairOrphanedRunningTools(ctx context.Context, c *Client, sessionID string, msgs []session.Message) {
	hasRunning := false
	for i := range msgs {
		for _, p := range msgs[i].Parts {
			if p.Tool != nil && p.Tool.State.Status == session.ToolStatusRunning {
				hasRunning = true
				break
			}
		}
		if hasRunning {
			break
		}
	}
	if !hasRunning {
		return // the common page carries no running part — no status call
	}
	statuses, err := c.GetSessionStatuses(ctx)
	if err != nil {
		return // indeterminate — render as-is, never false-abort
	}
	if liveTurnStatus(statuses[sessionID]) {
		return
	}
	for i := range msgs {
		for j := range msgs[i].Parts {
			if tool := msgs[i].Parts[j].Tool; tool != nil && tool.State.Status == session.ToolStatusRunning {
				tool.State.Status = session.ToolStatusError
				tool.State.Error = session.ToolAbortReasonHarnessRestart
			}
		}
	}
}

// liveTurnStatus reports whether a /session/status value means a turn is
// running RIGHT NOW (the part may legitimately be "running"). This is
// the repair's OWN deliberately-divergent answer, not the agentd status
// plane's lane-6 vocabulary (session_status_vocab.go, error =
// pre-idle live turn): here error is treated as turn-ended so an
// orphaned running part can close — the 2026-09-11 eternal-spinner
// repair would reintroduce itself if error held the part open.
// busy/retry/compacting are live; idle/error/absent mean no turn runs.
// Unknown values are conservatively live (wire drift must not
// manufacture false aborts).
func liveTurnStatus(s string) bool {
	switch s {
	case "", "idle", "error":
		return false
	default:
		return true
	}
}

// historyFromV2Store is the V2 store read on an already-resolved
// client. The 2.x endpoint is CURSORED ({data, cursor.next}, newest
// first — live-probed: the route ALWAYS emits a cursor at a page
// boundary; the EMPTY page is the observable end), so the walk pages
// at the route's hard limit until the store exhausts; the limit is
// then applied client-side by slicing the newest N, preserving the V1
// contract's "newest limit, oldest-first within the page" semantics.
// The paged read's per-page bodies stream-decode under the same 64MB
// per-page bound the V1 path's whole-body read carried.
// v2HistoryPageCeiling bounds the paged full-history read: 250 pages
// × 200 = 50k messages — far beyond any real session (the V1 route
// returned the whole list in one body; the 2.x route pages). A walk
// that exhausts the ceiling with a continuation cursor in hand FAILS
// LOUDLY — a silently truncated history page is the "can't get
// history" class wearing a different hat.
const v2HistoryPageCeiling = 250

func (a *Adapter) historyFromV2Store(ctx context.Context, c *Client, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	// Paged walk, newest-first (0.44.36's one-shot MessagesV2 read
	// only ever saw the route's first page — a big session's history
	// silently truncated). Pages ride the seam's legal limit; the
	// cursor in the body is the only exhaustion signal.
	rawMsgs := make([]V2Message, 0, 64)
	cursor := ""
	complete := false
	for page := 0; page < v2HistoryPageCeiling; page++ {
		raw, next, err := c.sessionMessagesRawV2(ctx, sessionID, v2MessagePageLimitMax, cursor)
		if err != nil {
			return nil, err
		}
		var pageBody struct {
			Data []V2Message `json:"data"`
		}
		if err := json.Unmarshal(raw, &pageBody); err != nil {
			return nil, fmt.Errorf("GET /api/session/%s/message (2.x history): decode page: %w", sessionID, err)
		}
		rawMsgs = append(rawMsgs, pageBody.Data...)
		// Live-probed termination semantics (2.4.5, ses_da344197):
		// the route ALWAYS emits a non-null cursor at the page
		// boundary — even when the page covered the whole store. The
		// observable end is the EMPTY page (0 rows; its cursor is
		// null). An empty page therefore terminates the walk whatever
		// its cursor says.
		if len(pageBody.Data) == 0 {
			complete = true
			break
		}
		if next == "" {
			complete = true
			break
		}
		// The page contract: GetHistoryPage(limit) needs the newest
		// `limit` messages — once enough are in hand, older pages
		// cannot change the answer.
		if limit > 0 && len(rawMsgs) >= limit {
			break
		}
		cursor = next
	}
	if !complete && (limit <= 0 || len(rawMsgs) < limit) {
		return nil, fmt.Errorf("session %s: 2.x history walk exceeded the %d-page ceiling with a continuation cursor in hand — refusing to serve a silently truncated transcript", sessionID, v2HistoryPageCeiling)
	}
	// rawMsgs is newest-first; reverse into chronological order.
	msgs := translateV2History(rawMsgs)
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	// #2596: an open turn whose process died (OOM kill, crash, SIGKILL)
	// has no turn end in the store and never will. It ends here, at read
	// time, as ABORTED_SYSTEM, so the user sees what happened instead of
	// a turn that silently vanished. Only an open tail costs the
	// liveness reads (interruptedTurnV2: row, registry, row; an idle row
	// stops after the first).
	if len(msgs) > 0 && v2OpenTurn(rawMsgs) && interruptedTurnV2(ctx, c, sessionID) {
		msgs = session.AttachInterruptedTurn(msgs)
	}
	// The #1342 transcript repair (see repairOrphanedRunningTools) and
	// the #1307 image repair.
	repairOrphanedRunningTools(ctx, c, sessionID, msgs)
	repairTextOnlyHistoryImages(ctx, c, sessionID, msgs)
	return msgs, nil
}

// Stream subscribes to the workspace's /api/event SSE endpoint, translates
// each event to session.Event, and sends on the returned channel. The
// channel closes when the context is canceled or the upstream closes
// the connection. Unknown event types are dropped (not sent on the
// channel). Scanner errors (connection breakage) are emitted as
// session.EventError events before the channel closes.
//
// Thread-safety: each Stream call opens its own HTTP connection. Safe
// for concurrent use across workspaces.
func (a *Adapter) Stream(ctx context.Context, userID, workspaceID, sessionID string) (<-chan session.Event, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// GET /api/event, translating the 2.x envelope + taxonomy.
	return a.streamV2(ctx, c)
}

func (a *Adapter) ListPending(ctx context.Context, userID, workspaceID, sessionID string) ([]session.InputRequest, error) {
	// ListPending queries opencode's pending form and permission lists
	// and unifies them into InputRequest values.
	// Implemented here because it is a synchronous poll, not a
	// stream — the same shape the proxy's pending-input UI calls.
	//
	// Error handling: transport errors and non-success responses
	// (other than 404-not-implemented) return ErrPendingUnavailable —
	// "pending set unknown", never "authoritative empty" — so a
	// connectivity failure does not mask as "no pending input".
	// 404 is treated as "endpoint not implemented in this opencode
	// version" and returns an authoritative empty.
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("%w: resolve workspace: %v", ErrPendingUnavailable, err)
	}
	// The 2.x global lists (/api/form + /api/permission/request).
	return a.listPendingV2(ctx, c, workspaceID, sessionID)
}

// AnswerQuestion posts the question-reply schema verbatim
// ({answers: string[][]}) — the endpoint is additionalProperties:false.
func (a *Adapter) AnswerQuestion(ctx context.Context, userID, workspaceID, requestID string, answers [][]string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// The 2.x arm resolves the form's session from the pending list and
	// replies on the session-scoped form route.
	return a.answerQuestionV2(ctx, c, requestID, answers)
}

// ReplyPermission posts the permission-reply schema verbatim
// ({reply, message?}).
func (a *Adapter) ReplyPermission(ctx context.Context, userID, workspaceID, requestID, reply, message string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// Replies on the session-scoped route with the decision-key body.
	return a.replyPermissionV2(ctx, c, requestID, reply, message)
}

// RejectInput dismisses a pending ask without an answer (#1313). The
// harness PREFIX-VALIDATES request IDs (a cross-kind post is a 400
// Params error, never a 404 — captured live, 4a r6/r8): a que_ id
// rejects on the question endpoint only and its 404 is the absence
// signal callers consume (S6); a per_ id goes straight to the
// permission reply; unprefixed ids keep the legacy probe order.
func (a *Adapter) RejectInput(ctx context.Context, userID, workspaceID, requestID string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// The prefix discipline on the 2.x id vocabulary (frm_/per_) — form
	// cancel by DELETE, permission reject by decision.
	return a.rejectInputV2(ctx, c, requestID)
}

func (a *Adapter) ListAvailableModels(ctx context.Context, userID, workspaceID string) ([]session.ModelInfo, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.AvailableModels(ctx)
}

func (a *Adapter) SetModel(ctx context.Context, userID, workspaceID, sessionID string, model session.ModelRef) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	fullID := model.ID
	if model.Provider != "" {
		fullID = model.Provider + "/" + model.ID
	}
	return c.PatchConfig(ctx, map[string]any{"model": fullID})
}

// ContextUsageFromEvent implements agent.Adapter. The opencode semantic:
// live prompt occupancy = input + cache.read + cache.write for the step
// that just finished (wire.Tokens.PromptTokens). Window is left unset —
// per-model windows come from ListAvailableModels, not usage events.
func (a *Adapter) ContextUsageFromEvent(eventType string, rawData string) (string, *session.ContextUsage, bool) {
	u, ok, err := wire.ParseStepUsage(eventType, rawData)
	if err != nil {
		a.logger.Warn("opencode usage event claims tokens but fails to decode — wire drift?",
			zap.Error(err), zap.String("eventType", eventType))
		return "", nil, false
	}
	if !ok {
		return "", nil, false
	}
	return u.SessionID, &session.ContextUsage{Used: u.Tokens.PromptTokens()}, true
}

// MeteringFromEvent implements agent.Adapter. opencode: session.updated
// events (unsuffixed on the live wire, version-suffixed in the persisted
// store) carry cumulative usage and model attribution under info.
// IsKnownEventType implements agent.Adapter via the wire taxonomy.
// --- Capabilities ---

func (a *Adapter) Capabilities() []session.Capability {
	// opencode supports: queue, reasoning
	// emission, and diff (via filediff when wired). Steer is supported
	// by the V2 API but not yet exposed by the platform; rewind/fork/
	// stash are not implemented upstream.
	caps := []session.Capability{
		session.CapQueue,
		session.CapReasoning,
	}
	if a.differ != nil {
		caps = append(caps, session.CapDiff)
	}
	return caps
}

// --- Credentials (folded from AgentRuntime) ---
//
// These delegate to the existing OpenCodeAgent rather than
// re-implementing. R3 from PR #714 review: the previous duplication
// created two maintenance paths and a behavior divergence
// (ValidateCredentials checked the `provider` key specifically vs.
// OpenCodeAgent's any-key check). Delegation keeps one source of
// truth; the agent.AgentRuntime implementation stays authoritative
// for credential validation and formatting.

func (a *Adapter) FormatProviderConfig(providers []agent.LLMProviderData) ([]byte, error) {
	return a.runtime.FormatProviderConfig(providers)
}

func (a *Adapter) ValidateCredentials(rawConfig []byte) (*agent.CredentialCheckResult, error) {
	return a.runtime.ValidateCredentials(rawConfig)
}
