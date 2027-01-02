// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// loopback.go — the in-pod tool seam: session/message surface methods on
// the contained Client. This is the ONLY place the agentd MCP tools'
// opencode wire knowledge lives (Rule 12: one seam, no scatter). Every
// method delegates to its 2.x body in loopback_v2.go (opencode 1.x is
// unsupported); the wire shapes are pinned there and by
// loopback_v2_test.go + loopback_integration_test.go; see
// docs/testing/agentd-mcp-tools-test-plan.md §2.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// SessionSummary is the canonical seam type (pkg/agent/seamclient.go)
// re-exported as an alias: the seam interface's types cannot live in
// either arm's package, and existing consumers of this package see
// zero churn.
type SessionSummary = agent.SessionSummary

// ImageAttachment is the canonical seam type, aliased (see
// SessionSummary).
type ImageAttachment = agent.ImageAttachment

// SendResult is the canonical seam type, aliased (see
// SessionSummary).
type SendResult = agent.SendResult

// ModelInfo is the canonical seam type, aliased (see
// SessionSummary).
type ModelInfo = agent.ModelInfo

// The opencode arm satisfies the harness seam interface — asserted
// HERE, at the arm, so signature drift breaks the build at the
// contained implementation, never at a call site.
var _ agent.SeamClient = (*Client)(nil)

// Compile-time observability assertion (#2192 Am. 10): the arm names
// itself for the statusz seam-routing block's mcp:seam-routed leg.
var _ agent.SeamArmReporter = (*Client)(nil)

// SeamArm reports this client's harness arm — the opencode arm (the
// #2192 mcp:seam-routed leg type-asserts it off the client the ONE
// selection point constructed; read-only, no I/O).
func (c *Client) SeamArm() string {
	return string(agent.AgentTypeOpenCode)
}

// ContractSessionList is the seam's lineage-facts read: the raw list
// body parsed through the contract translator (the ONLY surface
// carrying ParentID, translate.go) — the parse lives inside the arm,
// not at the caller.
func (c *Client) ContractSessionList(ctx context.Context, workspaceID string) ([]session.Session, error) {
	raw, err := c.SessionListRaw(ctx)
	if err != nil {
		return nil, err
	}
	return ParseSessionListWire(raw, workspaceID)
}

// nonTextExcerptMaxRunes bounds SendResult.NonTextExcerpt: enough to
// recognize what the model emitted instead of text, never enough to
// leak a full completion into an error string.
const nonTextExcerptMaxRunes = 256

// sessionIDPattern pins what may be interpolated into a seam URL path:
// the agent's opaque IDs. Anything else (control chars, slashes, "..")
// is rejected before any request is built — a sessionID containing a
// control character otherwise makes the URL unparseable or path-injects
// (review finding, PR #1364 — the pre-existing pattern this seam
// widened).
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// validateSessionID guards every seam method that interpolates an ID
// into a path.
func validateSessionID(sessionID string) error {
	if !sessionIDPattern.MatchString(sessionID) {
		return fmt.Errorf("invalid session id %q", sessionID)
	}
	return nil
}

// SessionExists is the by-ID existence probe: GET /api/session/{id} —
// 2xx means the session exists, a typed 404 means it does not, anything
// else is an error (indeterminate, never a silent false). Used by send_message's origin
// validation (#1465) — by-ID beats session-LIST membership there: the
// #1452 bug class leaves routine sessions live and readable by ID
// while never appearing in the list.
func (c *Client) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	return c.sessionExistsV2(ctx, sessionID)
}

// SessionCreate creates a session; title may be empty (omitted — the
// agent auto-titles).
func (c *Client) SessionCreate(ctx context.Context, title string) (string, error) {
	info, err := c.SessionCreateV2(ctx, title)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

// SessionRename sets a session's title (PATCH /api/session/{id}).
func (c *Client) SessionRename(ctx context.Context, sessionID, title string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return c.SessionRenameV2(ctx, sessionID, title)
}

// SessionDelete removes a session and its message history.
// Idempotent per the seam contract: a 404 (the session already gone)
// is success, not an error — the caller cannot distinguish "deleted
// just now" from "was already absent", and the #1470/#1882 existence
// contracts want exactly that verdict (#2176: the workflow executor's
// gone-mapping reads err == nil as gone).
func (c *Client) SessionDelete(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return c.SessionDeleteV2(ctx, sessionID)
}

// SplitModelRef splits a "provider/model" reference into its
// provider/model pair. First-segment routing (opencode's own rule — the adapter's
// modelOverride): "a/b/c" routes via "a" with model "b/c". A bare flat
// ID is unexpressible (opencode parses it as provider-with-empty-model)
// and is rejected before any wire call.
func SplitModelRef(model string) (providerID, modelID string, err error) {
	model = strings.TrimSpace(model)
	prov, id, ok := strings.Cut(model, "/")
	degenerate := !ok || prov == "" || id == "" ||
		strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") || strings.Contains(id, "//")
	if degenerate {
		// No concrete provider/model example here: this error is served
		// inside workspaces whose configured providers vary, and a
		// hardcoded example steers agents into names that 500 (#1598
		// ask 1). The caller's surface (agentd) points at list_models.
		return "", "", fmt.Errorf("model must be qualified as provider/model (e.g. \"provider-id/model-id\"), got %q", model)
	}
	return prov, id, nil
}

// SessionSend delivers one prompt and awaits the turn (sessionSendV2):
// an optional model ("provider/model", "" = session default — applied
// to the session first) and optional image attachments rendered as
// data-URL files. Returns the completed assistant exchange.
//
// The caller MUST NOT await a call to a session whose turn is waiting
// on this call (deadlock by construction); detached delivery is safe.
func (c *Client) SessionSend(ctx context.Context, sessionID, text, model string, images []ImageAttachment) (*SendResult, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return c.sessionSendV2(ctx, sessionID, text, model, images)
}

// clipRunes returns s truncated to at most max runes (an ellipsis marks
// the cut), rune-safe for multi-byte content.
func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// SessionSendAgent delivers one workflow agent-node turn (#2176, the
// executor's synchronous send) with the execution-derived dedupe key
// (#1327 — bounding the transcript to one message per logical execution
// across the engine's retries); see sessionSendAgentV2.
//
// Text joining is the EXECUTOR's semantics (every text part joined
// with "\n", empty text parts included) — deliberately different from
// SessionSend's MCP semantics (empty text parts dropped); both pins
// hold because the join lives in the arm that owns its caller's
// contract.
//
// A 404 fails with agent.ErrSessionNotFound (the typed definitive
// verdict); any other status verdict is the typed HTTPStatusError. The
// CALLER's context is the only bound.
func (c *Client) SessionSendAgent(ctx context.Context, sessionID, text, agentName, dedupeKey string) (*agent.AgentTurn, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return c.sessionSendAgentV2(ctx, sessionID, text, agentName, dedupeKey)
}

// AgentNames resolves opencode's live agent registry (GET /api/agent) —
// the A8 pre-validation source. An EMPTY set from a 200 is returned
// as-is: the pod-side caller (the agentd gate wrapper) is the one
// holding the "an empty registry is not a usable answer" ruling
// (agent_list_failed), because that ruling is about opencode's live
// answer, not the seam's shape.
func (c *Client) AgentNames(ctx context.Context) (map[string]struct{}, error) {
	return c.agentNamesV2(ctx)
}

// SessionCompactionCapable reports the arm's compaction verb: the
// compact route exists (below) — compaction is supported.
func (c *Client) SessionCompactionCapable() bool { return true }

// SessionSummarize compacts a session's history (POST
// /api/session/{id}/compact, sessionSummarizeV2). providerID/modelID,
// when set, become the session model first (the summarizer). Callers
// that must not block run this from a detached context.
func (c *Client) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return c.sessionSummarizeV2(ctx, sessionID, providerID, modelID)
}

// SessionList returns the typed session inventory (GET /api/session).
func (c *Client) SessionList(ctx context.Context) ([]SessionSummary, error) {
	return c.sessionListV2(ctx)
}

// SessionListRaw returns the unparsed GET /api/session body (the
// session_list tool passes it through verbatim — the raw shape is
// richer than the typed subset and is part of that tool's output
// contract).
func (c *Client) SessionListRaw(ctx context.Context) ([]byte, error) {
	return c.sessionListRawV2(ctx)
}

// SessionMessagesRaw returns one page of the message list plus the
// body cursor's continuation token ("" when exhausted).
func (c *Client) SessionMessagesRaw(ctx context.Context, sessionID string, limit int, cursor string) ([]byte, string, error) {
	return c.sessionMessagesRawV2(ctx, sessionID, limit, cursor)
}

// SessionMessageCount walks the message pagination (bounded) and
// returns the total message count. The bound keeps a pathological
// session from making the metadata call unbounded.
func (c *Client) SessionMessageCount(ctx context.Context, sessionID string) (int, error) {
	return c.sessionMessageCountV2(ctx, sessionID)
}

// SessionContextCount returns how many messages are currently inside the
// session's context window (GET /api/session/{id}/context).
func (c *Client) SessionContextCount(ctx context.Context, sessionID string) (int, error) {
	if err := validateSessionID(sessionID); err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/api/session/%s/context", c.baseURL, sessionID), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort drain
	if resp.StatusCode >= 400 {
		return 0, c.sessionStatusError("GET /api/session/"+sessionID+"/context", resp)
	}
	var out struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 16<<20), &out); err != nil {
		return 0, fmt.Errorf("GET /api/session/%s/context: decode: %w", sessionID, err)
	}
	return len(out.Data), nil
}

// SessionPromptTokens returns the approximate live context usage in
// tokens: the most recent COMPLETED assistant step's input + cache.read
// + cache.write (the Epic 36 formula — what the next prompt will
// actually cost the window). 0 when no assistant turn exists yet.
//
// Mid-turn, the in-flight assistant message carries a ZEROED token
// stamp (real usage lands at step completion — live-proven 2026-09-14:
// busy sessions reported no context usage because the scan stopped at
// the placeholder). Zero-total stamps are skipped; a real completion
// always carries input > 0, so busy sessions report the last completed
// step — the honest "as of last step" number.
func (c *Client) SessionPromptTokens(ctx context.Context, sessionID string) int64 {
	return c.sessionPromptTokensV2(ctx, sessionID)
}

// SessionModelRef resolves a session's current model: the
// sessionModelRefV2 fold (the session row's model field — the apply's
// landing place — first, the transcript attribution as the floor).
// Returns nil when no surface carries a model (the honest absence the
// caller's verification refuses).
func (c *Client) SessionModelRef(ctx context.Context, sessionID string) (*session.ModelRef, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return c.sessionModelRefV2(ctx, sessionID)
}

// SessionModelStamp is the seam's stamp read-back (design 0080 class
// 5): the session-model read (the SessionModelRef fold — the session
// row's model field + the transcript floor, sessionModelRefV2) rendered
// in the
// seam's SessionModelRef wire shape. A session whose surfaces all
// answer no model gets (nil, nil) — the caller's stamp verification
// refuses it (the born-model-blind shape is a verdict, never a pass).
// The row surface is what makes the FRESH modeled spawn verifiable:
// the apply lands on the row pre-charter, while the transcript
// is empty by construction (review round 0's finding).
func (c *Client) SessionModelStamp(ctx context.Context, sessionID string) (*agent.SessionModelRef, error) {
	m, err := c.SessionModelRef(ctx, sessionID)
	if err != nil || m == nil {
		return nil, err
	}
	return &agent.SessionModelRef{ID: m.ID, ProviderID: m.Provider}, nil
}

// SessionSetModel applies the model through the opencodeActor's pinned
// SwitchModel wire VERBATIM (sessionstate_wiring.go:1184 — the ≥ 1.18.15
// golden): POST /api/session/:id/model with {"model":{"id":…,
// "providerID":…}} — the providerID key, never the legacy "provider"
// key; a bare ref rides {"id":<flat>} (opencode resolves the provider).
// A harness refusal surfaces the typed HTTP status
// verdict the caller renders as model_apply_failed.
func (c *Client) SessionSetModel(ctx context.Context, sessionID string, ref agent.ModelRefWire) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	if ref.ID == "" {
		return fmt.Errorf("opencode model apply: empty model id")
	}
	wire := map[string]any{"id": ref.ID}
	if ref.Provider != "" {
		wire["providerID"] = ref.Provider
	}
	return c.postModel(ctx, sessionID, wire)
}

// ModelInfo resolves one model's catalog entry (GET /api/model):
// its context-window limit and whether it accepts image input.
func (c *Client) ModelInfo(ctx context.Context, providerID, modelID string) (*ModelInfo, error) {
	catalog, err := c.modelCatalogV2(ctx)
	if err != nil {
		return nil, err
	}
	for p, models := range catalog {
		if providerID != "" && p != providerID {
			continue
		}
		if m, ok := models[modelID]; ok {
			mi := m
			return &mi, nil
		}
	}
	return nil, fmt.Errorf("model %q not found in the workspace catalog (provider %q)", modelID, providerID)
}

// ModelCapabilities returns the whole capability catalog (GET
// /api/model) indexed provider → model → ModelInfo in ONE wire
// call. list_models joins this with the /provider name catalog so
// vision capability rides model discovery (#1598 ask 2) without N
// per-model round-trips.
func (c *Client) ModelCapabilities(ctx context.Context) (map[string]map[string]ModelInfo, error) {
	return c.modelCatalogV2(ctx)
}

// do stamps the shared Basic credential and content type on every seam
// request — the §D1 gate every opencode endpoint enforces.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	req.Header.Set("Content-Type", "application/json")
	return c.httpClient.Do(req)
}

// decodeStrict decodes exactly ONE JSON value from r and requires the
// stream to end there. A plain Decode silently accepts trailing bytes
// after the first value — the leg-10 wire-drift class (#1308: drifted
// or proxy-corrupted bytes riding a valid HTTP 200 parsing as a
// phantom success). Trailing whitespace (a final newline) stays
// acceptable.
func decodeStrict(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return fmt.Errorf("trailing bytes after JSON value: %w", err)
		}
		return errors.New("trailing bytes after JSON value")
	}
	return nil
}

// statusError renders a non-2xx into the typed status verdict
// (agent.HTTPStatusError — wraps ErrHTTPStatus, carries the numeric
// status) with the route, status, and a bounded body excerpt
// (validation messages name the offending field — load-bearing for
// callers diagnosing wire drift).
func (c *Client) statusError(route string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return &agent.HTTPStatusError{Op: route, Status: resp.StatusCode, Body: strings.TrimSpace(string(body))}
}

// sessionStatusError is statusError narrowed for SESSION-addressed
// routes (#2190): there — and only there — a 404 is the definitive
// not-found verdict, so it wraps agent.ErrSessionNotFound (the typed
// carrier agentd's isSessionNotFoundErr classifies via errors.Is,
// retiring the "status 404:" substring match). Callers' error text is
// byte-identical to the plain statusError verdict (the carrier
// delegates Error()); the V1 status marker survives alongside the
// verdict (ErrSessionNotFound's own contract). The boundary mirrors
// the adapter regime's httpSessionError discipline (#1340's
// 404-class-only rule): a list outage or a non-session route's 404
// (different meaning — pending gone, automation lookup miss) must
// NEVER carry the reap sentinel, so those keep statusError.
func (c *Client) sessionStatusError(route string, resp *http.Response) error {
	if resp.StatusCode == http.StatusNotFound {
		return &agent.SessionNotFoundError{Err: c.statusError(route, resp)}
	}
	return c.statusError(route, resp)
}

// seamDefaultTimeout bounds the seam's own requests when the caller supplies no
// deadline (the synchronous send inherits the caller's budget — a
// long generation is legitimate).
const seamDefaultTimeout = 10 * time.Minute

// NewLoopbackClient constructs a seam client for THIS pod's opencode.
// Keep-alive is deliberately disabled: the pinned opencode's server can
// silently drop idle pooled connections (live-debugged 2026-09-13 — a
// reused POST hangs forever on a ghost socket with no established
// connection and no FIN; fresh connections always complete). Loopback
// does not need reuse; correctness does.
// NewLoopbackClient builds the seam client for the pod's loopback
// opencode serve (keep-alives off — the loopback one-shot pattern).
// The optional opts land AFTER the transport defaults, so the pod
// wiring can pin the server generation (#2238:
// WithServerGeneration from the boot /api/info latch) while every
// existing two-arg caller is unchanged.
func NewLoopbackClient(baseURL, password string, opts ...Option) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	args := []Option{WithHTTPClient(&http.Client{
		Timeout:   seamDefaultTimeout,
		Transport: transport,
	})}
	args = append(args, opts...)
	return NewClient(baseURL, password, nil, args...)
}

// AutomationResponse is the raw passthrough of one automation API call:
// status + body verbatim. The trigger/workflow shapes are the platform's
// evolving API contract (types/workflows.go) — the seam deliberately
// does NOT re-model them; agentd tools pass JSON through and surface
// errors verbatim so schema evolution needs no agentd change.
type AutomationResponse struct {
	Status int
	Body   string
}

// automationCall is the shared transport for every /internal/v1/automation
// route: SA-token bearer (the pod-identity surface), JSON body in, status
// + body out. Non-2xx returns the body as an error (the platform's error
// JSON names the invalid field — load-bearing for tool users).
func (c *Client) automationCall(ctx context.Context, method, path, saToken string, body []byte) (*AutomationResponse, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+saToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		// Typed (agent.HTTPStatusError) since #2190: the route keeps its
		// byte-exact text ("automation API %s %s: status %d: %s") — the
		// carrier renders the same string — while callers can classify
		// the definitive-rejection verdict with errors.Is instead of
		// grepping text. The not-found verdict itself is declared ONLY
		// by the session-addressed twins (sessionGoneVerdict below), so
		// a trigger/board lookup 404 stays unclassified.
		return nil, &agent.HTTPStatusError{
			Op:     fmt.Sprintf("automation API %s %s", method, path),
			Status: resp.StatusCode,
			Body:   strings.TrimSpace(string(out)),
		}
	}
	return &AutomationResponse{Status: resp.StatusCode, Body: string(out)}, nil
}

// TriggerList lists the owner's triggers (pod-identity resolved).
func (c *Client) TriggerList(ctx context.Context, saToken, workspaceID string) (*AutomationResponse, error) {
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers?workspaceID=%s", workspaceID), saToken, nil)
}

// TriggerCreate creates a trigger. Routine bodies are workspace-stamped
// to this pod's workspace (the automation scoping rule) UNLESS the body
// carries targetWorkspaceId (#1729) — that key passes through verbatim
// for the platform's owner-rights gate on the named target workspace.
func (c *Client) TriggerCreate(ctx context.Context, saToken, workspaceID string, trigger json.RawMessage) (*AutomationResponse, error) {
	body, err := withWorkspaceID(trigger, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/triggers", saToken, body)
}

// TriggerGet fetches one trigger.
func (c *Client) TriggerGet(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// TriggerUpdate partially updates one trigger (nil = keep existing).
// The workspace rides the query; the patch body stays pure caller
// content — no scoping fields are injected into it.
func (c *Client) TriggerUpdate(ctx context.Context, saToken, workspaceID, id string, patch json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, patch)
}

// TriggerDelete removes one trigger.
func (c *Client) TriggerDelete(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/triggers/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// --- Task Board worker seam (design 0067 §4.3c, #1701) ----------------------

// boardRefPattern guards board task references interpolated into
// automation URLs: tsk-… short ids (design 0066's charset, case-tolerant
// — resolution is case-insensitive server-side) and UUID task ids.
// Nothing that could shape the path (separators, queries, traversal,
// percent-encoding) survives the charset.
var boardRefPattern = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// validateBoardRef refuses a malformed board task reference pre-wire.
func validateBoardRef(ref string) error {
	if !boardRefPattern.MatchString(ref) {
		return fmt.Errorf("invalid board task reference %q (expected tsk-… short id or task UUID)", ref)
	}
	return nil
}

// BoardTaskGet is board_read's item form (#1701): the worker's view of
// one task — charter, criteria, blocked-by, lease — resolved
// WORKSPACE-scoped server-side from the pod identity (r1-S1).
func (c *Client) BoardTaskGet(ctx context.Context, saToken, workspaceID, taskRef string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskRef); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s?workspaceID=%s", taskRef, workspaceID), saToken, nil)
}

// BoardPresencePublish is the design-0073 lane-1 publication: agentd's
// presence loop POSTs one batch of session_presence rows plus the
// per-workspace channel heartbeat to /internal/v1/automation/board/presence
// (the pod-identity seam; the platform upserts and stamps published_at —
// the POST itself is the loop's attestation). Machine-to-machine: the
// caller composes the body; the seam stamps workspaceID like every
// board route and passes rows through verbatim.
func (c *Client) BoardPresencePublish(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/board/presence", saToken, stamped)
}

// BoardGenerationUnhealthy is the empty-turn circuit breaker's report
// (2026-12-13 incident): agentd's breaker POSTs one trip report to
// /internal/v1/automation/board/generation-health when a claim-holder
// session's consecutive zero-part assistant turns cross the threshold
// — the platform parks the claim (pending_input origin
// provider_unhealthy) with the typed condition as the wait reason.
// Machine-to-machine: the caller composes the body; the seam stamps
// workspaceID like every board route.
func (c *Client) BoardGenerationUnhealthy(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/board/generation-health", saToken, stamped)
}

// boardWorkerPost is the shared transport for the worker seam's three
// POST routes: caller body verbatim + the resolver-spelling workspace
// stamp (the in-body convention the seam's resolve() reads first).
func (c *Client) boardWorkerPost(ctx context.Context, saToken, workspaceID, path string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, path, saToken, stamped)
}

// BoardHeartbeat is board_heartbeat: the lease-nudge response channel —
// extends only on a row carrying a live nudge (no periodic discipline).
// Requires the task's live claim token; the platform arbitrates.
func (c *Client) BoardHeartbeat(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/heartbeat", body)
}

// BoardReportThrottle is board_report_throttle: the 429 path — requeue
// without attempt penalty + cooldown on the task and the project's
// slots. Requires the task's live claim token; the platform arbitrates.
func (c *Client) BoardReportThrottle(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/throttle", body)
}

// BoardMoveStage is board_move_stage (worker projection): token-guarded
// stage writes; the pending_input exit is refused on this surface (a
// delegated worker is not the human the exit exists for). The platform
// arbitrates every stage-machine guard.
func (c *Client) BoardMoveStage(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/move-stage", body)
}

// BoardWait is board_wait (claim-wait lifecycle): the typed-wait entry
// verb — waitOn 'user' (today's pending_input flag-op, plus dress) or
// 'event' (the declarative park; grammar validated at the engine's verb
// edge). Token-guarded on every arm; the platform arbitrates.
func (c *Client) BoardWait(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/wait", body)
}

// BoardRecordVerdict is board_record_verdict (#1947 — the verdict
// channel): the spawned reviewer persona's ONE authorized write, keyed
// to the in_review claim its charter carries. The platform arbitrates
// the agent-surface token guard.
func (c *Client) BoardRecordVerdict(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/verdict", body)
}

// BoardRecordWrapUpVerdict is board_record_wrapup_verdict (the epic
// wrap-up review's close): the wrap-up reviewer persona's engine-owned
// verb — pass completes the epic iff still drained, gaps holds it open
// via the ordinary drain predicate. Claim-token-guarded on every
// surface; the platform arbitrates every guard.
func (c *Client) BoardRecordWrapUpVerdict(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/wrapup-verdict", body)
}

// BoardSetCriteriaMet is the #1946 scoped grant's worker call: the
// reviewer persona records one criterion's met flag on its OWN claimed
// row (claim-token-guarded; persona provenance arbitrated at the
// engine — a task worker's identical call refuses there: no persona
// claim, no grant).
func (c *Client) BoardSetCriteriaMet(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/tasks/set-criteria-met", body)
}

// --- Task Board manager seam (#1747, design 0067 §4.3c as amended) -------------
//
// The manager half: the same pod-identity seam, the FULL manager set at
// project/epic/task level. Bodies carry caller content verbatim + the
// resolver stamps (workspaceID, sessionId); flags ride queries.

// boardManagerBody stamps the manager resolver fields onto a caller body.
func boardManagerBody(body json.RawMessage, workspaceID, sessionID string) (json.RawMessage, error) {
	stamped, err := withWorkspaceID(body, workspaceID)
	if err != nil {
		return nil, err
	}
	if sessionID == "" {
		return stamped, nil
	}
	var m map[string]any
	if err := json.Unmarshal(stamped, &m); err != nil {
		return nil, err
	}
	m["sessionId"] = sessionID
	return json.Marshal(m)
}

// boardManagerPost issues a stamped POST to the board seam.
func (c *Client) boardManagerPost(ctx context.Context, saToken, workspaceID, sessionID, path string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, path, saToken, stamped)
}

// BoardManagerListTasks is board_list (#1837 P2a): one project's
// tasks + the derived ready set, workspace-scoped (open to any
// in-workspace session — the #1747 §5 manager grant is repealed,
// ruling 2026-10-27 / tsk-copper-refectory-generates).
// Identity rides the query (a body-less GET) as audit attribution.
func (c *Client) BoardManagerListTasks(ctx context.Context, saToken, workspaceID, sessionID, projectID, stage, failed string) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if stage != "" {
		q.Set("stage", stage)
	}
	if failed != "" {
		q.Set("failed", failed)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/projects/"+projectID+"/tasks?"+q.Encode(), saToken, nil)
}

// BoardManagerListProjects is board_list_projects (#2309, design 0078
// §2): the agent seam's project listing — the closed scope enum rides
// the query (the caller's resolved arm; the dispatch stamps "workspace"
// for the default arm when the tool arg is absent). Identity rides the
// query (a body-less GET) as audit attribution — the
// BoardManagerListTasks wire shape.
func (c *Client) BoardManagerListProjects(ctx context.Context, saToken, workspaceID, sessionID, scope string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/projects?"+q.Encode(), saToken, nil)
}

// BoardManagerHealth is board_health (#1837 P2a): the workspace's
// board health snapshot, manager-gated.
func (c *Client) BoardManagerHealth(ctx context.Context, saToken, workspaceID, sessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/health?"+q.Encode(), saToken, nil)
}

// BoardSubscribe is subscribe_board (design 0076 §9): arm one
// board-entity watch edge. The caller's RESOLVED session id is the
// subscriber — stamped onto the wire body (boardManagerPost's
// resolver discipline); {entity (wire kind), entityId, events?} ride
// verbatim; the platform's §4 guards own admission (entity exists,
// not terminal, closed vocabulary, cap 32, idempotent upsert).
func (c *Client) BoardSubscribe(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/subscriptions", body)
}

// BoardUnsubscribe is unsubscribe_board's wire leg (design 0076 §9):
// the entity-addressed DELETE — the wire kind + entity ref + the
// resolved subscriber ride the QUERY (the BoardRemoveDependency
// shape, one wire call); idempotent (the platform's absent-edge arm
// answers {"status":"not_subscribed"}).
func (c *Client) BoardUnsubscribe(ctx context.Context, saToken, workspaceID, sessionID, entity, entityID string) (*AutomationResponse, error) {
	if err := validateBoardRef(entityID); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	q.Set("entity", entity)
	q.Set("entityId", entityID)
	return c.automationCall(ctx, http.MethodDelete,
		"/internal/v1/automation/board/subscriptions?"+q.Encode(), saToken, nil)
}

// BoardListSubscriptions is the extended list_subscriptions' board
// consult (design 0076 §9): the caller's resolved session id rides
// the query (the BoardManagerListTasks wire shape) — one bounded
// consult, the agentd merges its local session registry with the
// response's board edges.
func (c *Client) BoardListSubscriptions(ctx context.Context, saToken, workspaceID, sessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/subscriptions?"+q.Encode(), saToken, nil)
}

// BoardGetConfig is board_get_config: the source-annotated config
// view at either tier — no projectId (the user tier's board-wide
// defaults) or one project's merged view. A READ, open to any
// in-workspace session (the #1747 §5 repeal); identity rides the
// query as audit attribution (board_list's body-less GET pattern).
func (c *Client) BoardGetConfig(ctx context.Context, saToken, workspaceID, sessionID, projectID string) (*AutomationResponse, error) {
	if projectID != "" {
		if err := validateBoardRef(projectID); err != nil {
			return nil, err
		}
	}
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if sessionID != "" {
		q.Set("sessionId", sessionID)
	}
	if projectID != "" {
		q.Set("projectId", projectID)
	}
	return c.automationCall(ctx, http.MethodGet,
		"/internal/v1/automation/board/config?"+q.Encode(), saToken, nil)
}

// BoardSetConfig is board_set_config: the tier-selected REPLACE write.
// The body carries {tier, projectId?, <config keys verbatim>} — the
// config payload rode a workspace file to the dispatch (design 0070's
// configFile discipline); here it is stamped and passed through. The
// platform validates; agentd re-models nothing.
func (c *Client) BoardSetConfig(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut, "/internal/v1/automation/board/config", saToken, stamped)
}

// BoardManagerProjectAction serves the project lifecycle verbs
// (archive/unarchive/pause/resume).
func (c *Client) BoardManagerProjectAction(ctx context.Context, saToken, workspaceID, sessionID, projectID, verb string) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/%s", projectID, verb), json.RawMessage(`{}`))
}

// BoardAdoptProject rebinds an orphaned board into THIS pod's own
// workspace — the destination is STAMPED platform-side from the pod
// identity (the BoardCreateProject discipline), so the wire body
// carries only the optional requestId.
func (c *Client) BoardAdoptProject(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/adopt", projectID), body)
}

// BoardCreateProject creates a board targeting THIS pod's workspace.
func (c *Client) BoardCreateProject(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID, "/internal/v1/automation/board/projects", body)
}

// BoardUpdateProject patches a project.
func (c *Client) BoardUpdateProject(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s", projectID), saToken, stamped)
}

// BoardCreateEpic creates a draft epic in a project.
func (c *Client) BoardCreateEpic(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/epics", projectID), body)
}

// BoardImportPlan materializes (or dry-run validates) a full plan.
func (c *Client) BoardImportPlan(ctx context.Context, saToken, workspaceID, sessionID, projectID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(projectID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/projects/%s/import-plan", projectID), body)
}

// BoardUpdateEpic patches an epic.
func (c *Client) BoardUpdateEpic(ctx context.Context, saToken, workspaceID, sessionID, epicID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s", epicID), saToken, stamped)
}

// BoardManagerEpicAction serves the epic lifecycle verbs
// (activate/pause/archive/unarchive).
func (c *Client) BoardManagerEpicAction(ctx context.Context, saToken, workspaceID, sessionID, epicID, verb string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	if len(body) == 0 {
		body = json.RawMessage(`{}`)
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s/%s", epicID, verb), body)
}

// BoardDeleteEpic cascades destructively (force rides the query).
func (c *Client) BoardDeleteEpic(ctx context.Context, saToken, workspaceID, sessionID, epicID string, force bool) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if force {
		q += "&force=true"
	}
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s%s", epicID, q), saToken, nil)
}

// BoardCreateTask creates a backlog task (inline dependsOn allowed).
func (c *Client) BoardCreateTask(ctx context.Context, saToken, workspaceID, sessionID, epicID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(epicID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/epics/%s/tasks", epicID), body)
}

// BoardUpdateTask patches a task.
func (c *Client) BoardUpdateTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	stamped, err := boardManagerBody(body, workspaceID, sessionID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPatch,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s", taskID), saToken, stamped)
}

// BoardManagerTaskAction serves the task pause/resume verbs.
func (c *Client) BoardManagerTaskAction(ctx context.Context, saToken, workspaceID, sessionID, taskID, verb string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/%s", taskID, verb), json.RawMessage(`{}`))
}

// BoardResumeTask is the task resume verb with its wire body (the
// requestId and the explicit rerun lever past the merged-PR hold).
func (c *Client) BoardResumeTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/resume", taskID), body)
}

// BoardRearmTask is the attempts-exhaustion re-pool (#1832 WS3).
func (c *Client) BoardRearmTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/rearm", taskID), body)
}

// BoardDeposeTask is S5's DEPOSED directive: depose a LAPSED claim,
// recording the salvage pointer (branch/PR/state) on the row.
func (c *Client) BoardDeposeTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/depose", taskID), body)
}

// BoardManagerMoveStage is the manager-grade stage move (#1832 WS2):
// the manager route's path — any in-workspace session (the #1747 §5
// gate is repealed, ruling 2026-10-27 / tsk-copper-refectory-generates)
// — same canonical MoveStage, manager-grade agent surface,
// session-attributed audit.
func (c *Client) BoardManagerMoveStage(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/move-stage", taskID), body)
}

// BoardManagerMoveStageBulk is #1836's bulk complete on the manager
// seam: one shared target stage across a batch, per-item result array
// (the single move's bulk twin; the bulk CLAIM variant deliberately
// does not exist here — task_start is owner-surface only).
func (c *Client) BoardManagerMoveStageBulk(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/tasks/move-stage-bulk", body)
}

// BoardManagerDeleteTasksBulk is #1836's sibling bulk delete on the
// manager seam: the delete_task(s) batch, ONE shared reconnect flag,
// per-item result array (board_delete_story's batch twin — delete IS a
// manager action; the bulk CLAIM stays owner-surface only).
func (c *Client) BoardManagerDeleteTasksBulk(ctx context.Context, saToken, workspaceID, sessionID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		"/internal/v1/automation/board/tasks/delete-bulk", body)
}

// BoardDeleteTask destructively removes a task (reconnect rides the query).
func (c *Client) BoardDeleteTask(ctx context.Context, saToken, workspaceID, sessionID, taskID string, reconnect bool) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if reconnect {
		q += "&reconnect=true"
	}
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s%s", taskID, q), saToken, nil)
}

// BoardAddDependency adds one dependency edge.
func (c *Client) BoardAddDependency(ctx context.Context, saToken, workspaceID, sessionID, taskID string, body json.RawMessage) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	return c.boardManagerPost(ctx, saToken, workspaceID, sessionID,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/dependencies", taskID), body)
}

// BoardRemoveDependency removes one dependency edge (DELETE; the
// resolver stamps ride the query).
func (c *Client) BoardRemoveDependency(ctx context.Context, saToken, workspaceID, sessionID, taskID, dependsOnID string) (*AutomationResponse, error) {
	if err := validateBoardRef(taskID); err != nil {
		return nil, err
	}
	if err := validateBoardRef(dependsOnID); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("?workspaceID=%s", workspaceID)
	if sessionID != "" {
		q += "&sessionId=" + url.QueryEscape(sessionID)
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/board/tasks/%s/dependencies/%s%s", taskID, dependsOnID, q), saToken, nil)
}

// BoardResourcePressure pushes the pod's resource-pressure sample
// (#1747 round 3 backpressure telemetry).
func (c *Client) BoardResourcePressure(ctx context.Context, saToken, workspaceID string, body json.RawMessage) (*AutomationResponse, error) {
	return c.boardWorkerPost(ctx, saToken, workspaceID, "/internal/v1/automation/board/resource-pressure", body)
}

// sessionGoneVerdict declares the platform-index not-found verdict on
// the session-addressed automation twins (SessionArchive /
// PlatformSessionDelete): their 404 means the platform's index lookup
// missed the id — the id-typo verdict agentd's archive/delete tools
// classify to append the #1663 near-miss clause (#1836: absence ≡
// miss ≡ foreign, all three surface identically). Every other
// automation 404 keeps its untyped verdict (a trigger/board lookup
// miss is not a session verdict).
func sessionGoneVerdict(err error) error {
	var se *agent.HTTPStatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return &agent.SessionNotFoundError{Err: err}
	}
	return err
}

// SessionArchive sets the platform-level archived marker on one session
// of this pod's workspace (#1627) via the pod-identity internal API.
func (c *Client) SessionArchive(ctx context.Context, saToken, workspaceID, sessionID string, archived bool) error {
	return c.SessionArchiveWithDecision(ctx, saToken, workspaceID, sessionID, archived, OrchestratorDecision{})
}

// OrchestratorDecision is the delete/archive caller's choice when the
// session is the workspace orchestrator (tsk-junior-henna-wounds): the
// role moves to Successor first, or a fresh orchestrator is provisioned
// first (Replace = "fresh"). Empty for ordinary sessions.
type OrchestratorDecision struct {
	Successor string
	Replace   string
}

func (d OrchestratorDecision) apply(body map[string]any) {
	if d.Successor != "" {
		body["successor"] = d.Successor
	}
	if d.Replace != "" {
		body["replace"] = d.Replace
	}
}

// SessionArchiveWithDecision is SessionArchive carrying the
// orchestrator decision.
func (c *Client) SessionArchiveWithDecision(ctx context.Context, saToken, workspaceID, sessionID string, archived bool, d OrchestratorDecision) error {
	req := map[string]any{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
		"archived":    archived,
	}
	d.apply(req)
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.automationCall(ctx, http.MethodPost, "/internal/v1/session-archive", saToken, body)
	return sessionGoneVerdict(err)
}

// PlatformSessionDelete hard-deletes one session of this pod's
// workspace on BOTH sides (agent store + platform index) via the
// pod-identity internal API — the same flow the REST DELETE rides.
// (Client.SessionDelete is the LOCAL agent-side seam delete.)
func (c *Client) PlatformSessionDelete(ctx context.Context, saToken, workspaceID, sessionID string) error {
	return c.PlatformSessionDeleteWithDecision(ctx, saToken, workspaceID, sessionID, OrchestratorDecision{})
}

// PlatformSessionDeleteWithDecision is PlatformSessionDelete carrying the
// orchestrator decision.
func (c *Client) PlatformSessionDeleteWithDecision(ctx context.Context, saToken, workspaceID, sessionID string, d OrchestratorDecision) error {
	req := map[string]any{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
	}
	d.apply(req)
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = c.automationCall(ctx, http.MethodPost, "/internal/v1/session-delete", saToken, body)
	return sessionGoneVerdict(err)
}

// SessionOrchestratorGet reads the workspace orchestrator pointer; with
// callerSessionID set the reply's "you" says whether the caller is it.
func (c *Client) SessionOrchestratorGet(ctx context.Context, saToken, workspaceID, callerSessionID string) (*AutomationResponse, error) {
	q := url.Values{}
	q.Set("workspaceID", workspaceID)
	if callerSessionID != "" {
		q.Set("callerSessionID", callerSessionID)
	}
	return c.automationCall(ctx, http.MethodGet, "/internal/v1/session-orchestrator?"+q.Encode(), saToken, nil)
}

// SessionOrchestratorSet moves the workspace orchestrator pointer to
// sessionID (session_set_orchestrator). Only the current orchestrator
// session may move it from inside the pod.
func (c *Client) SessionOrchestratorSet(ctx context.Context, saToken, workspaceID, sessionID, expected, callerSessionID string) (*AutomationResponse, error) {
	body, err := json.Marshal(map[string]string{
		"workspaceID":     workspaceID,
		"sessionID":       sessionID,
		"expected":        expected,
		"callerSessionID": callerSessionID,
	})
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/session-orchestrator", saToken, body)
}

// SessionArchivedSet returns the archived session IDs of this pod's
// workspace (#1627) — the session_metadata annotation source.
func (c *Client) SessionArchivedSet(ctx context.Context, saToken, workspaceID string) ([]string, error) {
	res, err := c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/session-archived?workspaceID=%s", workspaceID), saToken, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Archived []string `json:"archived"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return nil, err
	}
	return out.Archived, nil
}

// SessionShortIDEntry is one row of the platform's short-id registry
// (design 0066 §4.3): the durable API DB is the only place a short id
// is born; agentd replicates.
type SessionShortIDEntry struct {
	SessionID string `json:"sessionID"`
	ShortID   string `json:"shortID"`
}

// SessionShortIDRegistry pulls the workspace's full short-id registry —
// the agentd replica's boot + on-miss fill (GET /internal/v1/session-
// registry, pod-identity auth).
func (c *Client) SessionShortIDRegistry(ctx context.Context, saToken, workspaceID string) ([]SessionShortIDEntry, error) {
	res, err := c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/session-registry?workspaceID=%s", workspaceID), saToken, nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Sessions []SessionShortIDEntry `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// RegisterSessionShortID asks the control plane to register one session
// (mint-and-persist, idempotent — the single mint owner is the API's
// registration seam) and returns its short id. agentd NEVER mints.
func (c *Client) RegisterSessionShortID(ctx context.Context, saToken, workspaceID, sessionID string) (string, error) {
	body, err := json.Marshal(map[string]string{
		"workspaceID": workspaceID,
		"sessionID":   sessionID,
	})
	if err != nil {
		return "", err
	}
	res, err := c.automationCall(ctx, http.MethodPost, "/internal/v1/session-register", saToken, body)
	if err != nil {
		return "", err
	}
	var out struct {
		ShortID string `json:"shortID"`
	}
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil {
		return "", err
	}
	return out.ShortID, nil
}

// TriggerFires lists a trigger's fire audit rows — the debugging gold:
// per-fire status, error payloads, and the consecutive-failure trail.
func (c *Client) TriggerFires(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/triggers/%s/fires?workspaceID=%s", id, workspaceID), saToken, nil)
}

// TriggerRotateWebhookSecret rotates a webhook trigger's HMAC secret;
// the response {webhookSecret, webhookUrl} surfaces verbatim — the
// owner's credential delivered to the owner's agent.
func (c *Client) TriggerRotateWebhookSecret(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost,
		fmt.Sprintf("/internal/v1/automation/triggers/%s/rotate-secret?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowList lists the owner's workflows.
func (c *Client) WorkflowList(ctx context.Context, saToken, workspaceID string) (*AutomationResponse, error) {
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows?workspaceID=%s", workspaceID), saToken, nil)
}

// WorkflowCreate creates a workflow (spec passed through verbatim).
func (c *Client) WorkflowCreate(ctx context.Context, saToken, workspaceID string, workflow json.RawMessage) (*AutomationResponse, error) {
	body, err := withWorkspaceID(workflow, workspaceID)
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost, "/internal/v1/automation/workflows", saToken, body)
}

// WorkflowGet fetches one workflow.
func (c *Client) WorkflowGet(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowUpdate partially updates one workflow. The workspace rides
// the query; the patch body stays pure.
func (c *Client) WorkflowUpdate(ctx context.Context, saToken, workspaceID, id string, patch json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPut,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, patch)
}

// WorkflowDelete removes one workflow.
func (c *Client) WorkflowDelete(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodDelete,
		fmt.Sprintf("/internal/v1/automation/workflows/%s?workspaceID=%s", id, workspaceID), saToken, nil)
}

// WorkflowRun starts a manual run (the test loop's fire button). The
// body is CreateWorkflowRunRequest{input} — the run-input object, NOT a
// bare passthrough (the delegated handler binds this shape).
func (c *Client) WorkflowRun(ctx context.Context, saToken, workspaceID, id string, input json.RawMessage) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	body, err := json.Marshal(map[string]json.RawMessage{"input": input})
	if err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodPost,
		fmt.Sprintf("/internal/v1/automation/workflows/%s/runs?workspaceID=%s", id, workspaceID), saToken, body)
}

// WorkflowRuns lists a workflow's run history (statuses + error codes).
func (c *Client) WorkflowRuns(ctx context.Context, saToken, workspaceID, id string) (*AutomationResponse, error) {
	if err := validateAutomationID(id); err != nil {
		return nil, err
	}
	return c.automationCall(ctx, http.MethodGet,
		fmt.Sprintf("/internal/v1/automation/workflows/%s/runs?workspaceID=%s", id, workspaceID), saToken, nil)
}

// automationIDPattern guards interpolation into automation URLs: the
// platform's UUID IDs (uuid.New().String() — lowercase hex + dashes).
var automationIDPattern = regexp.MustCompile(`^[a-f0-9][a-f0-9-]{0,63}$`)

func validateAutomationID(id string) error {
	if !automationIDPattern.MatchString(id) {
		return fmt.Errorf("invalid automation id %q", id)
	}
	return nil
}

// withWorkspaceID merges workspaceID into a JSON object body (the
// resolver requires it in-body on every automation call).
func withWorkspaceID(raw json.RawMessage, workspaceID string) ([]byte, error) {
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("body must be a JSON object: %w", err)
	}
	// Drop any caller-supplied workspace scoping first — the SA-derived
	// workspace is the only truth (the API side re-stamps the DTO
	// spelling for the delegated handler).
	delete(body, "workspaceId")
	body["workspaceID"] = workspaceID
	return json.Marshal(body)
}
