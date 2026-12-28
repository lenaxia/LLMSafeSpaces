// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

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
	// verifyOnce lazily builds the dedicated delivery-verify HTTP
	// client (#1119 follow-up 2): fresh connections per request and
	// hard per-request bounds, immune to shared-pool wedges.
	verifyOnce    sync.Once
	verifyHTTPCli *http.Client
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
	// Generation dispatch (the 0.44.34 port lane, story 2): a 2.x pod
	// deleted the V1 route group — POST /session answers 405 there (the
	// incident's session_create_failed). The V2 arm (adapter_v2.go)
	// rides POST /api/session; the V1 body below is the rollback
	// state's wire, byte-identical.
	if c.isV2Server(ctx) {
		return a.createSessionV2(ctx, c, workspaceID, title)
	}
	body := map[string]any{}
	if title != "" {
		body["title"] = title
	}
	resp, err := a.doPost(ctx, c, "/session", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, a.httpError("POST /session", resp)
	}
	raw, err := readBody(resp, 64*1024)
	if err != nil {
		return nil, fmt.Errorf("POST /session: read body: %w", err)
	}
	return ParseSessionWire(raw, workspaceID)
}

func (a *Adapter) GetSession(ctx context.Context, userID, workspaceID, sessionID string) (*session.Session, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// Generation dispatch: the V1 GET answers the 2.x web-app HTML
	// catch-all (the incident's old-chat half — the by-ID resolve read
	// every session as gone). The V2 arm rides GET /api/session/:id.
	if c.isV2Server(ctx) {
		return a.getSessionV2(ctx, c, workspaceID, sessionID)
	}
	resp, err := a.doGet(ctx, c, "/session/"+sessionID)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, a.httpSessionError("GET /session/"+sessionID, resp)
	}
	raw, err := readBody(resp, 64*1024)
	if err != nil {
		return nil, fmt.Errorf("GET /session/%s: read body: %w", sessionID, err)
	}
	return ParseSessionWire(raw, workspaceID)
}

func (a *Adapter) ListSessions(ctx context.Context, userID, workspaceID string) ([]session.Session, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// Generation dispatch: the sidebar list must not parse the HTML
	// catch-all — the V2 arm walks the cursored GET /api/session pages.
	if c.isV2Server(ctx) {
		return a.listSessionsV2(ctx, c, workspaceID)
	}
	resp, err := a.doGet(ctx, c, "/session")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, a.httpError("GET /session", resp)
	}
	raw, err := readBody(resp, 1<<20)
	if err != nil {
		return nil, fmt.Errorf("GET /session: read body: %w", err)
	}
	return ParseSessionListWire(raw, workspaceID)
}

func (a *Adapter) RenameSession(ctx context.Context, userID, workspaceID, sessionID, title string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// Generation dispatch (#2269): the V1 PATCH answered the 2.x
	// web-app HTML catch-all with 200 — a silently-ignored rename. The
	// V2 arm rides PATCH /api/session/:id (a real rename route).
	if c.isV2Server(ctx) {
		return a.renameSessionV2(ctx, c, sessionID, title)
	}
	// PATCH, not POST: the pinned agent accepts POST /session/{id} with
	// 200 but IGNORES the body — renames silently never landed (found
	// 2026-09-13 via the loopback L2 leg; the SDK's sessionUpdate is
	// PATCH, live-verified to update the title immediately).
	body, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return fmt.Errorf("PATCH /session/%s: marshal: %w", sessionID, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch,
		c.baseURL+"/session/"+sessionID, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("PATCH /session/%s: build: %w", sessionID, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("PATCH /session/%s: %w", sessionID, err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return a.httpError("PATCH /session/"+sessionID, resp)
	}
	return nil
}

func (a *Adapter) DeleteSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// Generation dispatch (#2269): the V1 DELETE answered the 2.x HTML
	// catch-all 200 — a phantom success. The V2 arm rides DELETE
	// /api/session/:id (the typed-idempotent 404 preserved).
	if c.isV2Server(ctx) {
		return a.deleteSessionV2(ctx, c, sessionID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+"/session/"+sessionID, nil)
	if err != nil {
		return fmt.Errorf("DELETE /session/%s: build: %w", sessionID, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("DELETE /session/%s: %w", sessionID, err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		// #1836 r2 F1: a DELETE /session/{id} 404 is the definitive
		// session-not-found verdict, exactly the read routes' #1340
		// case — the session-route classifier (httpSessionError) wraps
		// ErrSessionNotFound there and only there, and the internal
		// delete route's absence classification (the destructive
		// retry contract: absence ≡ miss ≡ foreign → bare not_found)
		// reads that sentinel in the ADAPTER regime (the production
		// default posture).
		return a.httpSessionError("DELETE /session/"+sessionID, resp)
	}
	return nil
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
	// Send is synchronous: deliver via /session/:id/message (the V1
	// endpoint opencode uses for synchronous send). The response is
	// the completed assistant message.
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	// Generation dispatch: the V1 POST /session/:id/message route is
	// deleted on 2.x (405). The V2 arm (adapter_v2.go) prompts the
	// inbox and awaits the turn's terminal exchange — the port's
	// synchronous-send translation.
	if c.isV2Server(ctx) {
		return a.sendV2(ctx, c, sessionID, text, opts)
	}
	// attempt performs ONE full request — the identical POST + parse
	// sequence, re-issued verbatim on a retryable provider 429 (the
	// provider call happens inside opencode; the bridge's only honest
	// retry is the same prompt again — same text, same model, same
	// dedupe key, never a re-derived body).
	attempt := func() (*session.Message, error) {
		body := map[string]any{
			"parts": []map[string]any{
				{"type": "text", "text": text},
			},
		}
		if wire, ok := MessageModelOverrideWire(opts.Model); ok {
			// Object wire form (see modelOverride): a string here 400s every
			// per-prompt override on opencode 1.18.10.
			body["model"] = wire
		}
		if opts.DedupKey != "" {
			// #2257 (design 0076 §7.1): the send's client dedup key rides
			// the V1 body — additive, ignored by callers that omit it. The
			// admission boundary's idempotency belt for retried sends.
			body["dedupKey"] = opts.DedupKey
		}
		resp, err := a.doPost(ctx, c, "/session/"+sessionID+"/message", body)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close() //nolint:errcheck // best-effort drain
		if resp.StatusCode >= 400 {
			return nil, a.httpError("POST /session/"+sessionID+"/message", resp)
		}
		// Use a 64 MB cap (was 4 MB). A single assistant turn can exceed 4 MB
		// when the model emits verbose tool output (e.g. a large file read or
		// a long shell command dump). The previous 4 MB cap silently truncated
		// the response, causing json.Unmarshal to fail with "unexpected end of
		// JSON input" and the user's message to appear to vanish even though
		// the LLM completed successfully. 64 MB is generous for one message
		// while still bounding a malicious upstream. Use streaming decode via
		// json.NewDecoder instead of buffering+Unmarshal for consistency with
		// GetHistory's streaming path.
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if rerr != nil {
			return nil, fmt.Errorf("POST /session/%s/message: read: %w", sessionID, rerr)
		}
		msg, files, perr := ParseMessageWire(raw)
		if perr != nil {
			return nil, fmt.Errorf("POST /session/%s/message: decode: %w", sessionID, perr)
		}
		if len(files) > 0 && a.differ != nil {
			msg.Parts = append(msg.Parts, a.fileChangeParts(ctx, files)...)
		}
		return &msg, nil
	}
	// The provider-429 first line of defense (2026-12-13 incident):
	// retryable 429s wait their instructed interval (bounded backoff
	// otherwise) and re-issue the SAME request, up to the policy bound;
	// quota 429s fail fast; exhaustion returns the structured failed
	// turn with the last verbatim error + attempts made. Steer/queue
	// admissions keep their single-attempt semantics byte-identically.
	if opts.Admission != "" {
		return attempt()
	}
	return agent.SendWith429Retry(ctx, a.policy429, sessionID, a.notice429, attempt)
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
// EXISTING Client.SessionModelRef — the read that resolves the model
// on BOTH generations via its own isV2Server dispatch (the V1 row's
// model field; 2.x: the session row's model field — the apply's
// landing place — with the transcript attribution as the floor). NEVER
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
	// SendAsync uses opencode's V2 prompt endpoint with delivery:queue
	// (Epic 63). The response is admit-and-schedule; we return the
	// admitted message ID so the caller can correlate via Stream.
	//
	// DEPRECATED for new callers (#755, CLOSED SEV1 — and #1959's root
	// cause): on the pinned opencode 1.18.x the v2/ route group was
	// DELETED (1.18.10), so this POST 404s and the call always errors —
	// the board bounce re-dispatch rode it and every bounce fell back
	// to a fresh spawn (fixed: the board seams deliver via the V1 Send
	// now; see api/internal/app/board_worker_comms.go). The LIVE
	// delivery path is Send (V1 /session/:id/message). Remaining
	// production callers, kept intentionally:
	//   - api/internal/handlers/proxy_lifecycle.go — the
	//     OPENCODE_V2_DELIVERY outbox regime, gated OFF by default and
	//     requiring opencode ≥ 1.18.15 (where the V2 queue drains);
	//   - pkg/agent/systemnotices — the pass-through wrapper, reachable
	//     only through that regime.
	// Do NOT add new callers on the 1.18.x floor.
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
	// The V2 path is currently dormant on opencode 1.18.10 (#755: queue
	// never drained) but stays wired for revival — it must honor the same
	// model-form contract as Send: the object wire form or omitted, never
	// a bare ID or a string.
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
	// Abort uses the V1 /session/:id/abort endpoint. The V2 interrupt
	// endpoint (POST /api/session/:id/interrupt) was removed in opencode
	// 1.18.10 — the entire v2/ route group was deleted. On 1.18.10 the
	// V2 path returns 204 from a catch-all stub but does nothing (verified
	// live: a long V1 turn keeps running after V2 interrupt). The V1
	// /abort path returns 200 and actually stops the in-flight turn
	// (verified live: session transitions to idle within 3s).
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

// GetHistory returns the full message list, dispatched by the pod's
// opencode generation: the V1 store on 1.x pods (the rollback state's
// wire, unchanged), the V2 store on 2.x pods. AdapterV1/AdapterV2
// remain the EXPLICIT store choices (the #1314 delivery/store
// invariant) — the shared default follows the resolved generation.
func (a *Adapter) GetHistory(ctx context.Context, userID, workspaceID, sessionID string) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	if c.isV2Server(ctx) {
		return a.historyFromV2Store(ctx, c, workspaceID, sessionID, 0)
	}
	return a.historyFromV1Store(ctx, c, workspaceID, sessionID, 0)
}

// GetHistoryPage returns the NEWEST limit messages, dispatched the
// same way (V1 store on 1.x pods — the default posture's wire,
// unchanged; V2 store on 2.x pods).
func (a *Adapter) GetHistoryPage(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	if c.isV2Server(ctx) {
		return a.historyFromV2Store(ctx, c, workspaceID, sessionID, limit)
	}
	return a.historyFromV1Store(ctx, c, workspaceID, sessionID, limit)
}

// countWalkPageSize/countWalkMaxPages mirror the loopback client's
// SessionMessageCount contract: 500-message pages, a 40-page ceiling
// (20k messages) that keeps a pathological session bounded. The pinned
// 1.18.15 session list carries no count field (verified live, #1452),
// so this walk IS the cheapest count source at that pin.
const (
	countWalkPageSize = 500
	countWalkMaxPages = 40
)

// CountMessages walks the V1 message pagination and returns the total
// message count (#1481 — the session_index rebuild's ground truth).
// Pages are decoded as raw JSON values only (no part parsing — counting
// needs lengths, not shapes). The cursor contract (?limit&before= +
// X-Next-Cursor) lives entirely inside the seam.
func (a *Adapter) CountMessages(ctx context.Context, userID, workspaceID, sessionID string) (int, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return 0, err
	}
	// Generation dispatch (#2269): the V1 count walk reads the deleted
	// V1 pagination (X-Next-Cursor header — HTML catch-all on 2.x). The
	// V2 arm walks the cursored body envelope, same page size, same
	// ceiling, same truncation verdict.
	if c.isV2Server(ctx) {
		return a.countMessagesV2(ctx, c, sessionID)
	}
	total := 0
	cursor := ""
	for page := 0; page < countWalkMaxPages; page++ {
		url := "/session/" + sessionID + "/message?limit=" + strconv.Itoa(countWalkPageSize)
		if cursor != "" {
			url += "&before=" + cursor
		}
		resp, err := a.doGet(ctx, c, url)
		if err != nil {
			return total, err
		}
		n, next, perr := a.readCountPage(resp, "GET /session/"+sessionID+"/message")
		_ = resp.Body.Close() //nolint:errcheck // best-effort drain — on every path, immediately after the read
		if perr != nil {
			return total, perr
		}
		total += n
		if next == "" || n < countWalkPageSize {
			return total, nil
		}
		cursor = next
	}
	// The ceiling exhausted with a continuation cursor in hand: the
	// total is a floor, not ground truth — the rebuild must not persist
	// an authoritative undercount (#1481 round-1 finding).
	return total, fmt.Errorf("%d pages: %w", countWalkMaxPages, agent.ErrMessageCountTruncated)
}

// readCountPage decodes one page — raw JSON lengths only (counting
// needs lengths, not shapes) — and returns the X-Next-Cursor
// continuation token. Non-2xx surfaces through the adapter's typed
// session-error classifier (404 → gone). The CALLER owns Body.Close.
func (a *Adapter) readCountPage(resp *http.Response, label string) (n int, next string, err error) {
	if resp.StatusCode >= 400 {
		return 0, "", a.httpSessionError(label, resp)
	}
	var msgs []json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&msgs); err != nil {
		return 0, "", fmt.Errorf("%s: count page decode: %w", label, err)
	}
	return len(msgs), resp.Header.Get("X-Next-Cursor"), nil
}

func (a *Adapter) getHistoryV1(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.historyFromV1Store(ctx, c, workspaceID, sessionID, limit)
}

// historyFromV1Store is the V1 store read on an already-resolved
// client — the shared dispatch's 1.x arm and AdapterV1's explicit path
// share this core so the wire is one code path (LEG 3: byte-identical
// to the pre-dispatch V1 posture — same routes, same order, the ONE
// generation probe at the resolve).
func (a *Adapter) historyFromV1Store(ctx context.Context, c *Client, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	url := "/session/" + sessionID + "/message"
	if limit > 0 {
		url += "?limit=" + strconv.Itoa(limit)
	}
	resp, err := a.doGet(ctx, c, url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return nil, a.httpSessionError("GET /session/"+sessionID+"/message", resp)
	}
	// Stream-decode the history body instead of buffering it. This
	// avoids the silent-truncation failure mode when the upstream body
	// exceeds the readBody cap (issue #737: sessions >16 MiB).
	msgs, changedFilesPerMsg, downgraded, err := ParseHistoryStream(resp.Body, workspaceID)
	if err != nil {
		return nil, err
	}
	if downgraded > 0 {
		a.logger.Warn("opencode history: some messages could not be decoded and were downgraded to system notices",
			zap.Int("downgraded", downgraded),
			zap.Int("total", len(msgs)),
			zap.String("workspaceID", workspaceID),
			zap.String("sessionID", sessionID),
		)
	}
	// Produce FileChange parts for any message whose patch part
	// collected file paths. Skipped when no differ is wired.
	if a.differ != nil {
		for i := range msgs {
			if i >= len(changedFilesPerMsg) {
				break
			}
			files := changedFilesPerMsg[i]
			if len(files) > 0 {
				msgs[i].Parts = append(msgs[i].Parts, a.fileChangeParts(ctx, files)...)
			}
		}
	}
	repairOrphanedRunningTools(ctx, c, sessionID, msgs)
	repairTextOnlyHistoryImages(ctx, c, sessionID, msgs)
	return msgs, nil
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

// getHistoryV2Store serves history from the V2 store (design 0052) on
// a freshly resolved client — AdapterV2's explicit path. The shared
// dispatch's 2.x arm shares the core (historyFromV2Store).
func (a *Adapter) getHistoryV2Store(ctx context.Context, userID, workspaceID, sessionID string, limit int) ([]session.Message, error) {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return nil, err
	}
	return a.historyFromV2Store(ctx, c, workspaceID, sessionID, limit)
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
	// Same #1342 transcript repair as the V1 store path (one shared
	// rule; see repairOrphanedRunningTools). The #1307 image repair
	// rides the same shared rule.
	repairOrphanedRunningTools(ctx, c, sessionID, msgs)
	repairTextOnlyHistoryImages(ctx, c, sessionID, msgs)
	return msgs, nil
}

// fileChangeParts produces FileChange Part entries for the supplied
// paths via the wired filediff.Producer. Errors are logged and the
// parts are silently skipped — a git-diff failure must not fail the
// history call (the rest of the transcript is still valuable).
func (a *Adapter) fileChangeParts(ctx context.Context, files []string) []session.Part {
	if a.differ == nil || len(files) == 0 {
		return nil
	}
	diffs, err := a.differ.DiffFiles(ctx, files)
	if err != nil {
		a.logger.Warn("adapter: filediff failed; FileChange parts skipped",
			zap.Error(err), zap.Strings("files", files))
		return nil
	}
	parts := make([]session.Part, 0, len(diffs))
	for _, d := range diffs {
		status := session.ChangeModified
		if strings.HasPrefix(d.Patch, "diff --git a/"+d.Path) && strings.Contains(d.Patch, "--- /dev/null") {
			status = session.ChangeAdded
		} else if strings.Contains(d.Patch, "+++ /dev/null") {
			status = session.ChangeDeleted
		}
		parts = append(parts, session.Part{
			Type: session.PartFileChange,
			FileChange: &session.FileDiff{
				Path:   d.Path,
				Status: status,
				Patch:  d.Patch,
			},
		})
	}
	return parts
}

// Stream subscribes to the workspace's /event SSE endpoint, translates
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
	// Generation dispatch (#2269): the V1 GET /event answers the 2.x
	// web-app HTML catch-all — a 200 that yields ZERO events, the
	// silent zombie stream. The V2 arm subscribes GET /api/event and
	// translates the 2.x envelope + taxonomy.
	if c.isV2Server(ctx) {
		return a.streamV2(ctx, c)
	}

	// Open SSE connection to /event.
	url := fmt.Sprintf("%s/event", c.baseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build /event request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req) //nolint:bodyclose // Body is closed by the goroutine via defer; closing here would break the stream
	if err != nil {
		return nil, fmt.Errorf("connect to /event: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close() //nolint:errcheck,bodyclose // error path, best-effort close
		return nil, fmt.Errorf("/event returned %d", resp.StatusCode)
	}

	ch := make(chan session.Event, 32)
	go func() {
		defer resp.Body.Close() //nolint:errcheck
		defer close(ch)

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			if ctx.Err() != nil {
				return
			}
			line := scanner.Bytes()
			if len(line) == 0 || line[0] != 'd' {
				continue // skip non-data lines (event:, id:, blank)
			}
			data := bytes.TrimPrefix(line, []byte("data: "))
			if len(data) == len(line) {
				continue // not a data line
			}

			evt, ok := translateSSEEvent(data)
			if !ok {
				continue
			}
			select {
			case ch <- evt:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil && ctx.Err() == nil {
			select {
			case ch <- session.Event{Type: session.EventError, Error: &session.Error{Message: err.Error()}}:
			case <-ctx.Done():
			}
		}
	}()

	return ch, nil
}

// translateSSEEvent converts one opencode SSE event payload (the JSON
// after "data: ") to a session.Event. The wire shape is:
//
//	{"id":"...","type":"<event-type>","properties":{...}}
//
// The type maps to session.EventType; properties carry the payload
// (sessionID, messageID, parts, status, etc).
func translateSSEEvent(data []byte) (session.Event, bool) {
	var raw struct {
		Type       string          `json:"type"`
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return session.Event{}, false
	}

	translatedType := translateEventType(raw.Type)
	if translatedType == "" {
		return session.Event{}, false // unknown event type, drop
	}

	evt := session.Event{
		Type:      translatedType,
		Timestamp: time.Now().UTC(),
	}

	// Extract common fields from properties.
	var props struct {
		SessionID string          `json:"sessionID"`
		MessageID string          `json:"messageID"`
		PartID    string          `json:"partID"`
		Text      string          `json:"text"`
		Status    json.RawMessage `json:"status"`
		Error     json.RawMessage `json:"error"`
		Info      json.RawMessage `json:"info"`
	}
	_ = json.Unmarshal(raw.Properties, &props)
	evt.SessionID = props.SessionID
	evt.MessageID = props.MessageID
	evt.PartID = props.PartID
	evt.Delta = props.Text

	// session.status: extract status.type.
	if len(props.Status) > 0 {
		var st struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(props.Status, &st) == nil {
			evt.Status = translateStatus(st.Type)
		}
	}

	// session.error: error can be a string or an object.
	if len(props.Error) > 0 {
		// Try string first (observed in stream_events_test.go).
		var errStr string
		if json.Unmarshal(props.Error, &errStr) == nil {
			evt.Error = &session.Error{Message: errStr}
		} else {
			var errObj struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(props.Error, &errObj) == nil {
				evt.Error = &session.Error{Message: errObj.Message}
			}
		}
	}

	// #2495: the session-record family's TITLE — the pi's
	// EventSessionUpdated{Title} pattern mirrored on the opencode leg.
	// The V1 session-record frames carry the harness's own session
	// record in properties.info; its title (and the child-session
	// parent link) rides the contract event's Session so the platform
	// records sync live (the UX's session name — no reload).
	if translatedType == session.EventSessionUpdated && len(props.Info) > 0 {
		var info struct {
			ID       string `json:"id"`
			Title    string `json:"title"`
			ParentID string `json:"parentID"`
		}
		if json.Unmarshal(props.Info, &info) == nil && info.Title != "" {
			sid := info.ID
			if sid == "" {
				sid = props.SessionID
			}
			if sid != "" {
				evt.Session = &session.Session{ID: sid, Title: info.Title, ParentID: info.ParentID}
				if evt.SessionID == "" {
					evt.SessionID = sid
				}
			}
		}
	}

	// Parse input events via Dialect.
	d := &Dialect{}
	if d.IsQuestionAsked(raw.Type) {
		req, err := d.ParseQuestionRequest(raw.Type, raw.Properties)
		if err == nil && req != nil {
			evt.Input = &session.InputRequest{
				ID:        req.ID,
				SessionID: req.SessionID,
				Kind:      session.InputQuestion,
			}
			if len(req.Questions) > 0 {
				evt.Input.Question = req.Questions[0].Question
				evt.Input.Header = req.Questions[0].Header
				evt.Input.Multiple = req.Questions[0].Multiple
				evt.Input.Custom = req.Questions[0].Custom
				for _, o := range req.Questions[0].Options {
					evt.Input.Options = append(evt.Input.Options, session.InputOption{
						Label: o.Label, Description: o.Description,
					})
				}
			}
		}
	} else if d.IsPermissionAsked(raw.Type) {
		req, err := d.ParsePermissionRequest(raw.Type, raw.Properties)
		if err == nil && req != nil {
			evt.Input = &session.InputRequest{
				ID:         req.ID,
				SessionID:  req.SessionID,
				Kind:       session.InputPermission,
				Permission: req.Permission,
				Patterns:   req.Patterns,
				Always:     req.Always,
			}
		}
	}

	return evt, true
}

// translateEventType maps opencode SSE event types to session.Event
// types. Unknown types map to the empty string (the event is dropped
// by the caller).
func translateEventType(t string) session.EventType {
	// #2495: the store surface version-suffixes the session-record
	// family ("session.updated.1" — the wire seam's documented
	// tolerance, IsSessionUpdated); a suffixed frame's title must not
	// drop from the contract stream.
	if wire.IsSessionUpdated(t) {
		return session.EventSessionUpdated
	}
	switch t {
	case "session.status":
		return session.EventSessionStatus
	case "session.created":
		// The record's birth carries the initial title — the same
		// title-bearing family as the update (the contract has one
		// session-update event; the record's title rides it).
		return session.EventSessionUpdated
	case "message.part.delta":
		return session.EventPartDelta
	case "session.next.prompt.admitted":
		return session.EventMessageStart // admission = message lifecycle start
	case "session.next.prompted":
		return session.EventSessionStatus // promotion triggers a status check
	case "step.started":
		return session.EventPartStart
	case "step.ended":
		return session.EventPartEnd
	case "text.started":
		return session.EventPartStart
	case "text.ended":
		return session.EventPartEnd
	case "question.asked":
		return session.EventInputRequest
	case "question.replied", "question.rejected":
		return session.EventInputResolved
	case "permission.asked":
		return session.EventInputRequest
	case "permission.replied":
		return session.EventInputResolved
	case "session.error":
		return session.EventError
	default:
		return ""
	}
}

func (a *Adapter) ListPending(ctx context.Context, userID, workspaceID, sessionID string) ([]session.InputRequest, error) {
	// ListPending queries opencode's /question and /permission
	// endpoints (V1) and unifies them into InputRequest values.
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
	// Generation dispatch (#2269): the V1 /question + /permission
	// lists answered the 2.x HTML catch-all — the pending set parsed
	// as unknown on every poll. The V2 arm reads the 2.x global lists
	// (/api/form + /api/permission/request) through the shared ask
	// parsers, the SAME error contract (unknown, never a phantom
	// empty).
	if c.isV2Server(ctx) {
		return a.listPendingV2(ctx, c, workspaceID, sessionID)
	}
	d := &Dialect{} // existing parser
	var out []session.InputRequest

	qResp, qErr := a.doGet(ctx, c, d.QuestionListPath())
	if qErr != nil {
		a.logger.Warn("adapter ListPending: GET /question transport error",
			zap.Error(qErr), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
		return nil, fmt.Errorf("%w: GET /question: %v", ErrPendingUnavailable, qErr)
	}
	defer qResp.Body.Close() //nolint:errcheck // best-effort drain
	if qResp.StatusCode >= 400 && qResp.StatusCode != http.StatusNotFound {
		a.logger.Warn("adapter ListPending: GET /question returned error status",
			zap.Int("status", qResp.StatusCode))
		return nil, fmt.Errorf("%w: GET /question returned %d", ErrPendingUnavailable, qResp.StatusCode)
	}
	if qResp.StatusCode == http.StatusNotFound {
		// 404 = endpoint not implemented in this opencode version —
		// the documented authoritative empty. The body is an error
		// object and must not reach the array parser.
	} else {
		q, pErr := a.parsePendingQuestions(qResp)
		if pErr != nil {
			a.logger.Warn("adapter ListPending: GET /question body drift",
				zap.Error(pErr), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
			return nil, fmt.Errorf("%w: GET /question: %v", ErrPendingUnavailable, pErr)
		}
		out = append(out, q...)
	}

	pResp, pErr := a.doGet(ctx, c, d.PermissionListPath())
	if pErr != nil {
		a.logger.Warn("adapter ListPending: GET /permission transport error",
			zap.Error(pErr), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
		return nil, fmt.Errorf("%w: GET /permission: %v", ErrPendingUnavailable, pErr)
	}
	defer pResp.Body.Close() //nolint:errcheck // best-effort drain
	if pResp.StatusCode >= 400 && pResp.StatusCode != http.StatusNotFound {
		a.logger.Warn("adapter ListPending: GET /permission returned error status",
			zap.Int("status", pResp.StatusCode))
		return nil, fmt.Errorf("%w: GET /permission returned %d", ErrPendingUnavailable, pResp.StatusCode)
	}
	if pResp.StatusCode == http.StatusNotFound {
		// 404 = endpoint not implemented — authoritative empty (see
		// the /question arm).
	} else {
		p, pErr := a.parsePendingPermissions(pResp)
		if pErr != nil {
			a.logger.Warn("adapter ListPending: GET /permission body drift",
				zap.Error(pErr), zap.String("workspaceID", workspaceID), zap.String("sessionID", sessionID))
			return nil, fmt.Errorf("%w: GET /permission: %v", ErrPendingUnavailable, pErr)
		}
		out = append(out, p...)
	}
	return out, nil
}

// parsePendingQuestions reads /question response body and converts
// each entry to an InputRequest with Kind=InputQuestion. Uses the
// Dialect's ParseQuestionRequest to parse the full question shape
// (text, header, options, multiple, custom, tool) — NOT just id +
// sessionID. The previous stub parser (PR #717 review critical bug)
// discarded all content fields, producing blank question events in
// the SSE snapshot path.
func (a *Adapter) parsePendingQuestions(resp *http.Response) ([]session.InputRequest, error) {
	raw, rerr := readBody(resp, 1<<20)
	if rerr != nil {
		return nil, fmt.Errorf("read body: %w", rerr)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("malformed body: %w", err)
	}
	d := &Dialect{}
	out := make([]session.InputRequest, 0, len(items))
	for _, item := range items {
		req, err := d.ParseQuestionRequest("question.asked", item)
		if err != nil {
			return nil, fmt.Errorf("question item drift: %w", err)
		}
		if req == nil {
			continue
		}
		ir := session.InputRequest{
			ID:        req.ID,
			SessionID: req.SessionID,
			Kind:      session.InputQuestion,
		}
		// Flatten the first QuestionInfo into the InputRequest's
		// top-level fields. opencode's question.asked event carries
		// one QuestionsInfo per event in practice; the InputRequest
		// shape is the unified single-question representation.
		if len(req.Questions) > 0 {
			q := req.Questions[0]
			ir.Question = q.Question
			ir.Header = q.Header
			ir.Multiple = q.Multiple
			ir.Custom = q.Custom
			for _, o := range q.Options {
				ir.Options = append(ir.Options, session.InputOption{
					Label:       o.Label,
					Description: o.Description,
				})
			}
		}
		if req.Tool != nil {
			ir.Tool = &session.ToolRef{
				MessageID: req.Tool.MessageID,
				CallID:    req.Tool.CallID,
			}
		}
		out = append(out, ir)
	}
	return out, nil
}

// parsePendingPermissions reads /permission response body and converts
// each entry to an InputRequest with Kind=InputPermission. Uses the
// Dialect's ParsePermissionRequest to parse the full permission shape
// (permission, patterns, metadata, always, tool) — NOT just id +
// sessionID + permission. The previous stub parser discarded patterns,
// always, and tool, producing incomplete permission events.
func (a *Adapter) parsePendingPermissions(resp *http.Response) ([]session.InputRequest, error) {
	raw, rerr := readBody(resp, 1<<20)
	if rerr != nil {
		return nil, fmt.Errorf("read body: %w", rerr)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("malformed body: %w", err)
	}
	d := &Dialect{}
	out := make([]session.InputRequest, 0, len(items))
	for _, item := range items {
		req, err := d.ParsePermissionRequest("permission.asked", item)
		if err != nil {
			return nil, fmt.Errorf("permission item drift: %w", err)
		}
		if req == nil {
			continue
		}
		ir := session.InputRequest{
			ID:         req.ID,
			SessionID:  req.SessionID,
			Kind:       session.InputPermission,
			Permission: req.Permission,
			Patterns:   req.Patterns,
			Always:     req.Always,
		}
		if req.Tool != nil {
			ir.Tool = &session.ToolRef{
				MessageID: req.Tool.MessageID,
				CallID:    req.Tool.CallID,
			}
		}
		out = append(out, ir)
	}
	return out, nil
}

// AnswerQuestion posts the question-reply schema verbatim
// ({answers: string[][]}) — the endpoint is additionalProperties:false.
func (a *Adapter) AnswerQuestion(ctx context.Context, userID, workspaceID, requestID string, answers [][]string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// Generation dispatch (#2269): the V1 reply route is deleted on
	// 2.x (POST → 405 — the ask/answer flow hard-fails). The V2 arm
	// resolves the form's session from the pending list and replies on
	// the session-scoped form route.
	if c.isV2Server(ctx) {
		return a.answerQuestionV2(ctx, c, requestID, answers)
	}
	d := &Dialect{}
	resp, err := a.doPost(ctx, c, d.QuestionReplyPath(requestID), map[string]any{"answers": answers})
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return a.httpError("POST "+d.QuestionReplyPath(requestID), resp)
	}
	return nil
}

// ReplyPermission posts the permission-reply schema verbatim
// ({reply, message?}).
func (a *Adapter) ReplyPermission(ctx context.Context, userID, workspaceID, requestID, reply, message string) error {
	c, err := a.resolve(ctx, userID, workspaceID)
	if err != nil {
		return err
	}
	// Generation dispatch (#2269): the V1 permission reply route is
	// deleted on 2.x (POST → 405). The V2 arm replies on the
	// session-scoped route with the decision-key body.
	if c.isV2Server(ctx) {
		return a.replyPermissionV2(ctx, c, requestID, reply, message)
	}
	d := &Dialect{}
	body := map[string]any{"reply": reply}
	if message != "" {
		body["message"] = message
	}
	resp, err := a.doPost(ctx, c, d.PermissionReplyPath(requestID), body)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return a.httpError("POST "+d.PermissionReplyPath(requestID), resp)
	}
	return nil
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
	// Generation dispatch (#2269): the V1 reject/reply routes are
	// deleted on 2.x (POST → 405). The V2 arm re-bases the prefix
	// discipline on the 2.x id vocabulary (frm_/per_) — form cancel by
	// DELETE, permission reject by decision.
	if c.isV2Server(ctx) {
		return a.rejectInputV2(ctx, c, requestID)
	}
	d := &Dialect{}
	kind := d.KindByPrefix(requestID)
	isQ := kind == "question"
	isP := kind == "permission"
	if isQ || !isP {
		qResp, qErr := a.doPost(ctx, c, d.QuestionRejectPath(requestID), map[string]any{})
		if qErr != nil {
			if isQ {
				// Transport failure on the ask's own kind surfaces as-is —
				// falling through to a cross-kind post would trade the
				// real error for a guaranteed 400 (r10 f1).
				return qErr
			}
		} else {
			defer qResp.Body.Close() //nolint:errcheck // best-effort drain
			if qResp.StatusCode < 400 {
				return nil
			}
			if qResp.StatusCode != http.StatusNotFound || isQ {
				return a.httpError("POST "+d.QuestionRejectPath(requestID), qResp)
			}
		}
	}
	pResp, pErr := a.doPost(ctx, c, d.PermissionReplyPath(requestID), map[string]any{"reply": "reject"})
	if pErr != nil {
		return pErr
	}
	defer pResp.Body.Close() //nolint:errcheck // best-effort drain
	if pResp.StatusCode >= 400 {
		return a.httpError("POST "+d.PermissionReplyPath(requestID), pResp)
	}
	return nil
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
	// opencode as bundled in 1.18.10 supports: queue (V2), reasoning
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
