// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package pi

// seamclient.go — the PI ARM of the harness seam client
// (pkg/agent.SeamClient, #2175/#2164 scope 5). On a pi pod the
// harness port (:4096) is the supervise-pi bridge serving only
// /v1/pi/* (pi_bridge.go) — every opencode-shaped HTTP call 404s.
// This client speaks that bridge surface from inside the pod, so the
// agentd MCP tools route through the same dumb-pipe contract the
// API-side PodTransport drives.
//
// Composition, not re-derivation: the command vocabulary, response
// envelope, event records, settle wait, and file-transcript parses
// are the package's existing machinery — this file only maps the
// SeamClient method set onto it. Deviations from the opencode arm's
// behavior are all MCP-contract-driven and recorded here:
//
//   - Raw bodies (SessionListRaw / SessionMessagesRaw) marshal the
//     TYPED views — the bridge contract forbids forging opencode
//     shapes ("a pi pod is honestly a pi pod", pi_bridge.go).
//   - Images render onto the prompt command (cmdPrompt's images
//     field) instead of a message file part.
//   - The #1307 read-side image rule (image BYTES never cross the
//     seam) is enforced at PI TRANSLATE TIME (translate.go's
//     stripPiImageBlocks): pi's image blocks carry mimeType+data
//     keys, a shape the read-surface stripper opencode-shaped bodies
//     rely on (mime/url/uri) cannot see — so the arm owns its strip,
//     with the imageOmitted marker, at the same translate step the
//     opencode arm strips its own shapes.
//   - SessionSummarize IS pi's manual compaction — the compact RPC
//     command (rpc-commands.md #compact, pinned v1.8.0 (verified identical on v1.5.2); the #2222
//     "declared divergence" was a mis-read of the pinned surface).
//     Model overrides are refused typed (pi summarizes with the
//     session's current model); the busy policy (pi's compact aborts
//     a running turn, so it is never fired at one) is
//     compactSession's — the ONE mechanism.
//   - SessionContextCount / SessionPromptTokens answer 0 — the
//     unknown encoding (the live legs cost one child attach per
//     metadata row; 0 is "no evidence", never a guess).
//   - Rows carry the SUPERVISOR-PROBED agent version (the --version
//     probe's answer, injected at construction the same way the busy
//     truth is — #2227: sessions[0].Version was never set, rendering
//     agent_version empty on every pi metadata call).
//   - The catalog fetch memoizes per CLIENT instance: the client is
//     constructed once per tool invocation, so the memo bounds one
//     metadata render's N ModelInfo lookups to ONE ephemeral control
//     child spawn (the per-row spawn storm would regress the exact
//     child-attach cost posture the 0-encoding exists to defend)
//     while keeping per-invocation freshness — the opencode arm's
//     GET /config/providers has the same lifetime.
//   - Gone-class errors carry errPiSessionGone, whose phrasing the
//     #1663 did-you-mean machinery classifies unchanged.
//   - Busy truth (GetSessionStatuses) is INJECTED by the construction
//     point from the supervise-pi harness-status snapshot (the
//     design-0055 busy authority) — probing per-session get_state for
//     a busy census would queue behind the very turns being asked
//     about.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// SeamBridgeClient is pkg/agent.SeamClient's pi arm: one workspace's
// in-pod bridge, one status injection.
type SeamBridgeClient struct {
	a         *Adapter
	t         Transport
	statusFn  func(ctx context.Context) map[string]string
	versionFn func() string
	logger    *zap.Logger

	// catalogMu guards catalogMemo: the per-instance (=
	// per-tool-invocation) memo of the control child's model catalog.
	// Only successful fetches memoize — a failed fetch retries on the
	// next lookup (fail-open, never a cached empty).
	catalogMu   sync.Mutex
	catalogMemo []piModelObject
}

// Compile-time arm assertion: signature drift breaks HERE.
var _ agent.SeamClient = (*SeamBridgeClient)(nil)

// Compile-time observability assertion (#2192 Am. 10): the arm names
// itself for the statusz seam-routing block's mcp:seam-routed leg.
var _ agent.SeamArmReporter = (*SeamBridgeClient)(nil)

// SeamArm reports this client's harness arm — the pi arm (the #2192
// mcp:seam-routed leg type-asserts it off the client the ONE
// selection point constructed; read-only, no I/O).
func (c *SeamBridgeClient) SeamArm() string {
	return string(agent.AgentTypePi)
}

// SeamClientOption tunes the loopback seam client at construction.
type SeamClientOption func(*SeamBridgeClient)

// WithSeamStatusProvider injects the busy-truth source
// (GetSessionStatuses): the supervise-pi harness-status snapshot as
// id→status. The source rides the CALLER's context — a read that can
// dial (the suite's bridge twin) honors the calling arm's cancellation
// and never outlives it. Without one, statuses are empty — no busy
// evidence, never a probe.
func WithSeamStatusProvider(fn func(ctx context.Context) map[string]string) SeamClientOption {
	return func(c *SeamBridgeClient) { c.statusFn = fn }
}

// WithSeamVersionProvider injects the agent-version source the rows'
// Version field reports: the supervise-pi harness-status snapshot's
// AgentVersion (the supervisor's --version probe, #2227). Without
// one, Version stays empty — unreported, never guessed.
func WithSeamVersionProvider(fn func() string) SeamClientOption {
	return func(c *SeamBridgeClient) { c.versionFn = fn }
}

// NewLoopbackSeamClient constructs the pi arm against the in-pod
// bridge (baseURL "http://127.0.0.1:4096", the workspace password the
// bridge's Basic gate checks). The construction is owned by the ONE
// harness-selection point in cmd/workspace-agentd.
func NewLoopbackSeamClient(baseURL, password string, opts ...SeamClientOption) *SeamBridgeClient {
	t := NewLoopbackTransport(baseURL, password)
	c := &SeamBridgeClient{
		a:      NewAdapter(t, nil),
		t:      t,
		logger: zap.NewNop(),
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// NewLoopbackTransport is the exported loopback Transport for in-pod
// consumers that need MORE than the SeamClient method set — the
// agentd-side session-state authority's event pump (per-session SSE
// subscriptions) and its adapter-backed seams (admission, actions)
// drive the same bridge surface the API-side PodTransport drives. One
// construction surface, two in-tree consumers; the loopbackTransport
// stays unexported so every caller lands here.
func NewLoopbackTransport(baseURL, password string) Transport {
	return newLoopbackTransport(baseURL, password)
}

// loopbackTransport is the in-pod Transport: one fixed bridge target
// (no per-workspace resolution — this pod IS the workspace). The wire
// client (bridgeSessionClient) is shared with PodTransport.
type loopbackTransport struct {
	tgt          target
	client       *http.Client
	slowClient   *http.Client
	streamClient *http.Client
}

func newLoopbackTransport(baseURL, password string) *loopbackTransport {
	baseURL = strings.TrimRight(baseURL, "/")
	return &loopbackTransport{
		tgt: target{baseURL: baseURL, password: password},
		client: &http.Client{
			Timeout: 120 * time.Second,
		},
		slowClient: &http.Client{
			// The compact budget (the summarization-turn command): the
			// one RPC whose envelope is a full LLM turn — the
			// 2026-12-11 incident class. See bridgeSessionClient.slow.
			Timeout: CompactCallBudget,
		},
		streamClient: &http.Client{
			// No Timeout: SSE subscriptions live as long as the
			// caller's context (PodTransport's stance).
			Transport: &http.Transport{MaxIdleConnsPerHost: 8},
		},
	}
}

var _ Transport = (*loopbackTransport)(nil)

func (t *loopbackTransport) sessionClient(sessionID string) *bridgeSessionClient {
	return &bridgeSessionClient{
		doer:      t.client,
		slow:      t.slowClient,
		streamer:  t.streamClient,
		tgt:       t.tgt,
		sessionID: sessionID,
	}
}

func (t *loopbackTransport) Session(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	return t.sessionClient(sessionID), nil
}

func (t *loopbackTransport) CreateSession(ctx context.Context, userID, workspaceID, sessionID string) (SessionClient, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	if err := t.tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID, map[string]any{}, nil); err != nil {
		return nil, err
	}
	return t.sessionClient(sessionID), nil
}

func (t *loopbackTransport) Control(ctx context.Context, userID, workspaceID string) (SessionClient, error) {
	sc := t.sessionClient("")
	sc.control = true
	return sc, nil
}

func (t *loopbackTransport) ListSessionFiles(ctx context.Context, userID, workspaceID string) ([]SessionFileMeta, error) {
	var out struct {
		Sessions []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			ModifiedAt string `json:"modifiedAt"`
			SizeBytes  int64  `json:"sizeBytes"`
		} `json:"sessions"`
	}
	if err := t.tgt.call(ctx, t.client, http.MethodGet, "/v1/pi/sessions", nil, &out); err != nil {
		return nil, err
	}
	metas := make([]SessionFileMeta, 0, len(out.Sessions))
	for _, s := range out.Sessions {
		mod := time.Time{}
		if s.ModifiedAt != "" {
			if ts, err := time.Parse(time.RFC3339Nano, s.ModifiedAt); err == nil {
				mod = ts
			}
		}
		metas = append(metas, SessionFileMeta{ID: s.ID, Name: s.Name, ModifiedAt: mod, SizeBytes: s.SizeBytes})
	}
	return metas, nil
}

func (t *loopbackTransport) OpenSessionFile(ctx context.Context, userID, workspaceID, sessionID string) (io.ReadCloser, error) {
	resp, err := t.tgt.do(ctx, t.client, http.MethodGet, "/v1/pi/sessions/"+sessionID+"/file", nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pi session %s file: %w", sessionID, errPiSessionGone)
	}
	if resp.StatusCode >= 400 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("pi session file fetch: %s", resp.Status)
	}
	return resp.Body, nil
}

func (t *loopbackTransport) RemoveSessionFile(ctx context.Context, userID, workspaceID, sessionID string) error {
	return t.tgt.call(ctx, t.client, http.MethodDelete, "/v1/pi/sessions/"+sessionID, nil, nil)
}

// Release routes to the bridge's release endpoint (the pod-side stop
// leg, #2265 M3 §3.5 — DELETE-shaped-but-PERSISTING: nothing unlinks).
func (t *loopbackTransport) Release(ctx context.Context, userID, workspaceID, sessionID string) error {
	return t.tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID+"/release", nil, nil)
}

// KillSession routes to the bridge's kill endpoint (the stop
// escalation, abort_escalate.go): the live child is killed at once and
// the persisted file kept.
func (t *loopbackTransport) KillSession(ctx context.Context, userID, workspaceID, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	return t.tgt.call(ctx, t.client, http.MethodPost, "/v1/pi/sessions/"+sessionID+"/kill", nil, nil)
}

var _ ChildKiller = (*loopbackTransport)(nil)

// SessionBusy is the bridge aggregator's busy verdict for the session
// (the stop escalation's idle check — no child RPC).
func (t *loopbackTransport) SessionBusy(ctx context.Context, _, _, sessionID string) (bool, error) {
	return sessionBusyFromStatus(ctx, t.tgt, t.client, sessionID)
}

var _ SessionBusyReader = (*loopbackTransport)(nil)

// --- SeamClient: session lifecycle ---------------------------------------

// SessionCreate spawns a pinned child with a platform-minted id and
// best-effort title (the adapter's CreateSession ruling: the minted id
// is the platform's session identity; a name-set failure is re-settable).
func (c *SeamBridgeClient) SessionCreate(ctx context.Context, title string) (string, error) {
	s, err := c.a.CreateSession(ctx, "", "", title)
	if err != nil {
		return "", err
	}
	return s.ID, nil
}

// SessionRename is set_session_name.
func (c *SeamBridgeClient) SessionRename(ctx context.Context, sessionID, title string) error {
	return c.a.RenameSession(ctx, "", "", sessionID, title)
}

// SessionDelete is the file unlink.
func (c *SeamBridgeClient) SessionDelete(ctx context.Context, sessionID string) error {
	return c.a.DeleteSession(ctx, "", "", sessionID)
}

// SessionList is the typed view: file scan + title scan (adapter's
// ListSessions), recency-ordered, mapped onto the seam's summary
// shape. Slug is opencode's alias layer — pi has none, and an empty
// slug degrades title-only alias resolution (honest, never forged).
// Time carries the persisted file's clock (mtime-or-created), pi's
// only session clock — the same signal the adapter sorts on —
// rendered in the seam's epoch-millisecond contract. Model is the
// adapter's file-scan fold (#2227) and Version the supervisor probe's
// answer — both zero-attach reads off truth the listing already
// touches.
func (c *SeamBridgeClient) SessionList(ctx context.Context) ([]agent.SessionSummary, error) {
	sessions, err := c.a.ListSessions(ctx, "", "")
	if err != nil {
		return nil, err
	}
	version := ""
	if c.versionFn != nil {
		version = c.versionFn()
	}
	out := make([]agent.SessionSummary, 0, len(sessions))
	for i := range sessions {
		s := &sessions[i]
		row := agent.SessionSummary{ID: s.ID, Title: s.Title, Version: version}
		if s.Model != nil {
			row.Model = &agent.SessionModelRef{ID: s.Model.ID, ProviderID: s.Model.Provider}
		}
		if s.Time != nil && !s.Time.StartedAt.IsZero() {
			// The seam's Time contract is epoch MILLISECONDS (the
			// opencode V1 fields every consumer reads with
			// time.UnixMilli — mcp_tools.go's metadata render). The
			// pi file clock converts ONCE, here, at the arm boundary;
			// seconds would render every pi session as 1970.
			row.Time.Created = s.Time.StartedAt.UnixMilli()
			row.Time.Updated = s.Time.StartedAt.UnixMilli()
		}
		out = append(out, row)
	}
	return out, nil
}

// SessionListRaw marshals the typed rows — the session_list tool's
// output contract, arm-honest.
func (c *SeamBridgeClient) SessionListRaw(ctx context.Context) ([]byte, error) {
	rows, err := c.SessionList(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

// SessionMessagesRaw pages the persisted transcript (the file IS the
// store): the last `limit` messages, arm-honest marshaled body, no
// cursor (pi's transcript is one durable file — the read is one page).
func (c *SeamBridgeClient) SessionMessagesRaw(ctx context.Context, sessionID string, limit int, cursor string) ([]byte, string, error) {
	if cursor != "" {
		// No arm support for foreign cursors; the only in-tree caller
		// (session_read) always opens at "".
		return nil, "", fmt.Errorf("pi seam: cursor paging is not a pi transcript concept (cursor %q)", cursor)
	}
	msgs, err := c.a.fileTranscript(ctx, "", "", sessionID)
	if err != nil {
		return nil, "", err
	}
	if limit > 0 && len(msgs) > limit {
		msgs = msgs[len(msgs)-limit:]
	}
	body, err := json.Marshal(msgs)
	if err != nil {
		return nil, "", err
	}
	return body, "", nil
}

// SessionExists is dir-scan membership (works while no child lives).
func (c *SeamBridgeClient) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	if err := validateSessionID(sessionID); err != nil {
		return false, err
	}
	metas, err := c.t.ListSessionFiles(ctx, "", "")
	if err != nil {
		return false, err
	}
	for _, m := range metas {
		if m.ID == sessionID {
			return true, nil
		}
		if m.ID == "" && sessionIDFromName(m.Name) == sessionID {
			return true, nil
		}
	}
	return false, nil
}

// SessionMessageCount is the file scan (the #1481 ground truth).
func (c *SeamBridgeClient) SessionMessageCount(ctx context.Context, sessionID string) (int, error) {
	return c.a.CountMessages(ctx, "", "", sessionID)
}

// SessionContextCount answers 0 — pi exposes no in-context message
// count without a per-row child attach; 0 is the unknown encoding,
// never an error.
func (c *SeamBridgeClient) SessionContextCount(ctx context.Context, sessionID string) (int, error) {
	return 0, nil
}

// SessionPromptTokens answers 0 (same unknown encoding).
func (c *SeamBridgeClient) SessionPromptTokens(ctx context.Context, sessionID string) int64 {
	return 0
}

// ContractSessionList is the adapter's file-scan session mapping,
// workspace-stamped.
func (c *SeamBridgeClient) ContractSessionList(ctx context.Context, workspaceID string) ([]session.Session, error) {
	return c.a.ListSessions(ctx, "", workspaceID)
}

// --- SeamClient: messaging ----------------------------------------------

// SessionSend delivers one user message synchronously (the opencode V1
// parity): attach, optional per-prompt model override, subscribe
// BEFORE prompting (rpc.md), prompt (images rendered onto the
// command), settle wait, and the authoritative final message off the
// transcript.
func (c *SeamBridgeClient) SessionSend(ctx context.Context, sessionID, text, model string, images []agent.ImageAttachment) (res *agent.SendResult, err error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	sc, err := c.t.Session(ctx, "", "", sessionID)
	if err != nil {
		return nil, err
	}
	if model != "" {
		ref, err := seamModelRef(model)
		if err != nil {
			return nil, err
		}
		if err := c.a.setSessionModel(ctx, sc, ref); err != nil {
			return nil, err
		}
	}
	// The events subscription is bounded to THIS call: the settle read
	// needs it only while the send runs. create_session's background
	// delivery carries a detached (WithoutCancel) context — an
	// unbounded subscription would outlive the send and leak the SSE
	// stream forever.
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, err := sc.Events(subCtx)
	if err != nil {
		return nil, err
	}
	var imgs []piImage
	for _, att := range images {
		imgs = append(imgs, piImage{
			Type:     "image",
			Data:     base64.StdEncoding.EncodeToString(att.Data),
			MimeType: att.MIME,
		})
	}
	data, err := call(ctx, sc, cmdPrompt(text, "followUp", imgs))
	if err != nil {
		return nil, err
	}
	d := piDispositionData{}
	if err := decodeInto(data, &d); err == nil && d.Disposition == dispositionHandled {
		// An extension/input handler consumed the prompt; no run
		// started (rpc.md) — the adapter's Send returns the same
		// verdict, and the verdict surfaces TYPED (handledMessage's
		// posture): a bare &agent.SendResult{} here was the surviving
		// silent-empty (the 2026-12-20 review round 1) — consumers read
		// SendResult.Text and cannot distinguish a handled prompt from
		// an empty reply, the F2 failure signature B2's fidelity
		// retires: never silence.
		m := handledMessage()
		return &agent.SendResult{MessageID: m.ID, Text: m.Text}, nil
	}
	settled, aborted, streamErr := waitForSettle(ctx, events)
	if streamErr != nil && !settled {
		return nil, fmt.Errorf("pi seam send: stream: %w", streamErr)
	}
	page, err := c.a.historyPage(ctx, sc, "", sessionID, 1)
	if err != nil {
		return nil, err
	}
	// The settle verdict is the TRANSCRIPT's (the authoritative read —
	// the adapter Send's documented posture: a lost settle frame never
	// fails a turn whose reply landed). The decision table below is
	// seamSettleVerdict; its typed arms are the F2 fix (B2's fidelity:
	// never silence — the two pre-fix &agent.SendResult{}, nil returns).
	return seamSettleVerdict(page, settled, aborted)
}

// SessionCompactionCapable is the typed capability probe: pi HAS a
// manual compaction verb — the compact RPC command (rpc-commands.md
// #compact, pinned v1.8.0 (verified identical on v1.5.2)). The parity audit's "declared divergence"
// (#2222: "pi compacts automatically at its own threshold — §1.5")
// mis-read the pinned surface: pi ALSO compacts on demand, and this
// arm drives it. The call-time busy policy (never fire pi's compact
// at a running turn — it aborts the turn) is compactSession's, the
// ONE mechanism, not this probe's.
func (c *SeamBridgeClient) SessionCompactionCapable() bool { return true }

// SessionSummarize is pi's manual compaction: the compact RPC command
// (rpc-commands.md #compact) issued against the session's child —
// synchronous (the response envelope arrives after the summarization
// completes), the session's CURRENT model doing the summarizing. A
// provider/model override is REFUSED typed (never silently dropped):
// pi's compact takes no model, and a set_model+compact dance would
// move the WHOLE session onto the override model and keep it there —
// a persistent side effect the caller never asked for. pi's own
// success:false verdicts surface through the call()'s piCallError
// family, with ONE mapped class: the benign verdicts ("Already
// compacted", "Nothing to compact (session too small)") mean the
// compaction postcondition already holds — they answer success so a
// retry after a completed compaction succeeds (the 2026-12-11
// incident's second act: the retry 502'd on "Already compacted").
// "No model selected" and every unknown verdict stay errors.
func (c *SeamBridgeClient) SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error {
	if providerID != "" || modelID != "" {
		return fmt.Errorf("pi: compaction always uses the session's current model — a summarizing-model override is not a pi concept; omit model")
	}
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	sc, err := c.t.Session(ctx, "", "", sessionID)
	if err != nil {
		return err
	}
	if _, err = call(ctx, sc, cmdCompact()); err != nil {
		if isBenignCompactVerdict(err) {
			return nil
		}
		return err
	}
	return nil
}

// SessionSummarizeVerdict is SessionSummarize's diagnosability twin:
// the SAME compact verb, the verdict CARRIED instead of mapped. The
// benign family ("Already compacted", "Nothing to compact (session too
// small)" — isBenignCompactVerdict) means the compaction postcondition
// already holds, so the production mapping answers success — but a
// caller asserting a REAL compaction (the B5 scheduled_at_boundary
// witness) must know the verb REFUSED: no compaction started, and the
// completion evidence is absent by the harness's own verdict, not lost.
// Returns ("compacted", nil) on a real summarization; the harness's
// verdict VERBATIM ("Nothing to compact (session too small)", …) with
// nil error on the benign refusals; ("", err) on every other failure.
func (c *SeamBridgeClient) SessionSummarizeVerdict(ctx context.Context, sessionID, providerID, modelID string) (string, error) {
	if providerID != "" || modelID != "" {
		return "", fmt.Errorf("pi: compaction always uses the session's current model — a summarizing-model override is not a pi concept; omit model")
	}
	if err := validateSessionID(sessionID); err != nil {
		return "", err
	}
	sc, err := c.t.Session(ctx, "", "", sessionID)
	if err != nil {
		return "", err
	}
	if _, err = call(ctx, sc, cmdCompact()); err != nil {
		if pe, ok := err.(*piCallError); ok && isBenignCompactVerdict(err) {
			return pe.message, nil
		}
		return "", err
	}
	return "compacted", nil
}

// --- SeamClient: workflow executor (#2176) --------------------------------

// SessionSetModel applies one model ref over the bridge — pi's
// set_model command (cmdSetModel, transport.go) with BOTH halves: pi
// REQUIRES the provider half (the child's model identifies as
// provider/model), so an unqualified flat ref refuses typed — never a
// silent model-less dispatch (design 0077 §5.1's model_apply_failed
// verdict names exactly this requirement). The adapter's pinned
// setSessionModel wire is the ONE path (its drift gates hold it).
func (c *SeamBridgeClient) SessionSetModel(ctx context.Context, sessionID string, ref agent.ModelRefWire) error {
	if ref.Provider == "" {
		return fmt.Errorf("pi requires provider/model: set_model carries both halves (model ref %q has no provider)", ref.ID)
	}
	return c.a.SetSessionModel(ctx, "", "", sessionID, &session.ModelRef{ID: ref.ID, Provider: ref.Provider})
}

// SessionModelStamp is the seam's stamp read-back (design 0080 class
// 5): the adapter's DEDICATED model read — the LIVE get_state fold
// (what the child actually boots with; never the file-scan listing
// fold) — rendered in the seam's SessionModelRef wire shape. A pi-down
// read is an error and a session pi reports gone fails typed
// (agent.ErrSessionNotFound): the caller's stamp verification refuses
// both (an unvalidatable read is never a pass). A state carrying no
// model answers (nil, nil) — the caller refuses it (the
// born-model-blind shape is a verdict, never a pass).
func (c *SeamBridgeClient) SessionModelStamp(ctx context.Context, sessionID string) (*agent.SessionModelRef, error) {
	m, err := c.a.SessionModelRef(ctx, "", "", sessionID)
	if err != nil || m == nil {
		return nil, err
	}
	return &agent.SessionModelRef{ID: m.ID, ProviderID: m.Provider}, nil
}

// SessionSendAgent delivers one workflow agent-node turn on pi wiring
// — the executor's create → send → turn-end → history contract, one
// composition: the adapter's Send (subscribe-before-prompt, prompt,
// settle at agent_settled, the authoritative final message off the
// transcript). Deviations, both recorded on the seam interface:
//   - agentName: pi has no named agents. A non-empty name is REFUSED
//     (typed) rather than silently dropped — the wired path reaches
//     this send only after the AgentNames gate refused named
//     dispatches; this refusal is the tripwire for direct calls that
//     skipped the gate (the silent persona-less fallback the A8
//     ruling condemns).
//   - dedupeKey: pi's prompt command has no client-supplied
//     message-id concept, so the key rides the send's DEDUP KEY —
//     the bridge's #2257 session-message admission (design 0076
//     §7.1): a re-drive of the same key no-ops at the bridge with
//     the synthetic "handled" disposition instead of minting a
//     second turn (the 2026-12-13 duplicate-delivery class, closed
//     for the workflow leg exactly as the admitter leg was). The
//     transcript's cardinality across re-drives is therefore bounded
//     by the key, not the caller's retry policy alone.
//
// A session pi reports gone fails with errPiSessionGone
// (agent.ErrSessionNotFound) — the typed definitive verdict the
// executor maps to session_not_found.
func (c *SeamBridgeClient) SessionSendAgent(ctx context.Context, sessionID, text, agentName, dedupeKey string) (*agent.AgentTurn, error) {
	if agentName != "" {
		return nil, fmt.Errorf("pi: no named agents (refusing the name, never a silent persona-less drop; the A8 gate owns the wired verdict): %w", agent.ErrSeamUnsupported)
	}
	m, err := c.a.Send(ctx, "", "", sessionID, text, session.SendOpts{DedupKey: dedupeKey})
	if err != nil {
		return nil, fmt.Errorf("pi agent turn: %w", err)
	}
	turn := &agent.AgentTurn{
		MessageID: m.ID,
		Text:      seamTurnText(m),
	}
	if m.Model != nil {
		turn.ModelID = m.Model.ID
	}
	if m.Error != nil {
		// The turn completed with a run error: the turn's identity
		// rides back (the session exists, the transcript holds the
		// entry) and the error fails the node — the same envelope
		// shape the opencode arm gives a failed turn.
		return turn, fmt.Errorf("pi agent turn %s: %s: %s", m.ID, m.Error.Code, m.Error.Message)
	}
	return turn, nil
}

// seamResultText is the SendResult.Text read (the synchronous seam
// response's reply text): Message.Text first (the user/system carriers
// hold it there), else the TEXT parts joined "\n" in wire order — the
// opencode SendResult's shape. The join is the F2 fix (the 2026-12-19
// rev-2 real-LLM verification): pi's assistant replies carry their text
// in Parts with Message.Text EMPTY by the adapter's construction
// (translateAssistantMessage builds session.AssistantMessage(id, parts, …)
// — the transcript contract's split), so a bare `Text: last.Text` read
// settled every pi reply as an empty string — the B5 compaction suite's
// "fill turn settled EMPTY" red was this read, not the harness's.
func seamResultText(m *session.Message) string {
	if m == nil {
		return ""
	}
	if m.Text != "" {
		return m.Text
	}
	var texts []string
	for _, p := range m.Parts {
		if p.Type == session.PartText && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// seamSettleVerdict is SessionSend's post-settle decision table — the
// settle verdict comes from the TRANSCRIPT (the authoritative read; the
// adapter Send's documented posture: a lost settle frame never fails a
// turn whose reply landed, so stream-end-without-settle over a complete
// reply returns that reply). The typed arms are the F2 fix (the
// 2026-12-19 rev-2 real-LLM verification; B2's fidelity — never
// silence): the two pre-fix `&agent.SendResult{}, nil` returns were a
// silent empty wearing a success — every consumer (the compaction
// suite's settle witness, the model-call tools) reads SendResult.Text
// and a silent "" is indistinguishable from a real empty answer. The
// arms name which no-response shape happened:
//
//	aborted, any page            → typed abort (pre-existing)
//	empty page, !settled         → stream ended without agent_settled — outcome UNKNOWN
//	empty page, settled          → the completed-empty turn class
//	complete reply               → the authoritative read (the parts-joined text)
//	failed turn (message error)  → the result rides + the typed error
func seamSettleVerdict(page []session.Message, settled, aborted bool) (*agent.SendResult, error) {
	if len(page) == 0 {
		if aborted {
			return nil, fmt.Errorf("pi seam send: aborted before any assistant response")
		}
		if !settled {
			return nil, fmt.Errorf("pi seam send: the event stream ended without agent_settled and the transcript holds no assistant response — turn outcome unknown (never a silent empty settle)")
		}
		return nil, fmt.Errorf("pi seam send: settled with no assistant response on the transcript (the completed-empty turn class — never a silent empty settle)")
	}
	last := page[len(page)-1]
	out := &agent.SendResult{
		MessageID: last.ID,
		Text:      seamResultText(&last),
	}
	if last.Model != nil {
		out.ModelID = last.Model.ID
	}
	if last.Error != nil {
		return out, fmt.Errorf("pi seam send: %s: %s", last.Error.Code, last.Error.Message)
	}
	return out, nil
}

// seamTurnText flattens one transcript message to the turn text the
// executor's "response" field carries: user/system messages hold
// Message.Text; assistant messages carry their text in PARTS (the
// contract's split) — the text parts join in wire order. A
// non-assistant final entry (steer consumed mid-run, ...) keeps its
// own Text verbatim.
func seamTurnText(m *session.Message) string {
	if m == nil {
		return ""
	}
	if m.Text != "" {
		return m.Text
	}
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == session.PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// AgentNames is the typed unsupported verdict: pi has no
// named-agent registry at all, so there is nothing to list — every
// non-empty agent name is agent_not_found BY CONSTRUCTION (a
// permanent verdict about the harness, which the executor's A8 gate
// renders; the board spawner degrades the dispatch persona-less on
// exactly that code).
func (c *SeamBridgeClient) AgentNames(_ context.Context) (map[string]struct{}, error) {
	return nil, fmt.Errorf("pi: no named-agent registry (pi has no agent/persona concept): %w", agent.ErrSeamUnsupported)
}

// Abort is the adapter's clear_queue → abort → requeue dance (the
// queued-input-survives contract).
func (c *SeamBridgeClient) Abort(ctx context.Context, sessionID string) error {
	return c.a.Abort(ctx, "", "", sessionID)
}

// GetSessionStatuses is the injected busy truth. Without an injection:
// empty map — no busy evidence, never a probe of busy children. The
// source rides the caller's context (a dialing read honors the
// calling arm's cancellation).
func (c *SeamBridgeClient) GetSessionStatuses(ctx context.Context) (map[string]string, error) {
	if c.statusFn == nil {
		return map[string]string{}, nil
	}
	if m := c.statusFn(ctx); m != nil {
		return m, nil
	}
	return map[string]string{}, nil
}

// --- SeamClient: catalog --------------------------------------------------

// AvailableModels is get_available_models off the control child (the
// adapter mapping — written once).
func (c *SeamBridgeClient) AvailableModels(ctx context.Context) ([]session.ModelInfo, error) {
	return c.a.ListAvailableModels(ctx, "", "")
}

// catalog pulls get_available_models off the control child (one decode
// shared by ModelInfo and ModelCapabilities), memoized per client
// instance (#2227): the control surface is an EPHEMERAL child spawn
// per call, and session_metadata resolves ModelInfo once per row —
// without the memo a pod with N sessions would spawn N children per
// metadata render, the exact per-row attach cost the 0-encoding
// exists to avoid. The client is constructed once per tool
// invocation (seamClientWithPassword), so the memo's freshness
// horizon is one invocation — the same per-call resolution cadence
// the opencode arm's GET /config/providers keeps (and the pi catalog
// is itself spawn-frozen: children read models.json at boot). Only a
// successful fetch memoizes; a failure retries on the next lookup.
func (c *SeamBridgeClient) catalog(ctx context.Context) ([]piModelObject, error) {
	c.catalogMu.Lock()
	if c.catalogMemo != nil {
		memo := c.catalogMemo
		c.catalogMu.Unlock()
		return memo, nil
	}
	c.catalogMu.Unlock()
	sc, err := c.t.Control(ctx, "", "")
	if err != nil {
		return nil, err
	}
	data, err := call(ctx, sc, cmdGetAvailableModels())
	if err != nil {
		return nil, err
	}
	res := piModelsData{}
	if err := decodeInto(data, &res); err != nil {
		return nil, fmt.Errorf("pi get_available_models: decode: %w", err)
	}
	c.catalogMu.Lock()
	c.catalogMemo = res.Models
	c.catalogMu.Unlock()
	return res.Models, nil
}

// seamModelImageInfo renders one catalog entry's image-input verdict:
// the input modality list is the only truthful image signal pi
// carries (a "image" modality = image input; an absent list = the
// #1307 unknown, never flattened into false).
func seamModelImageInfo(m piModelObject) agent.ModelInfo {
	info := agent.ModelInfo{ContextLimit: m.ContextWindow}
	if len(m.Input) > 0 {
		info.ImageInputKnown = true
		for _, in := range m.Input {
			if strings.EqualFold(in, "image") {
				info.ImageInput = true
				break
			}
		}
	}
	return info
}

// ModelInfo scans the raw catalog for one provider/model pair (nil
// when absent — the caller's unknown-is-not-text-only posture).
func (c *SeamBridgeClient) ModelInfo(ctx context.Context, providerID, modelID string) (*agent.ModelInfo, error) {
	models, err := c.catalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, m := range models {
		if m.Provider == providerID && m.ID == modelID {
			info := seamModelImageInfo(m)
			return &info, nil
		}
	}
	return nil, nil
}

// ModelCapabilities is the per-provider, per-model capability map
// (list_models' vision join) off the same control-child catalog.
func (c *SeamBridgeClient) ModelCapabilities(ctx context.Context) (map[string]map[string]agent.ModelInfo, error) {
	models, err := c.catalog(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]agent.ModelInfo)
	for _, m := range models {
		if m.Provider == "" || m.ID == "" {
			continue
		}
		if out[m.Provider] == nil {
			out[m.Provider] = make(map[string]agent.ModelInfo)
		}
		out[m.Provider][m.ID] = seamModelImageInfo(m)
	}
	return out, nil
}

// seamModelRef parses the "provider/model" override string the MCP
// tools carry.
func seamModelRef(model string) (*session.ModelRef, error) {
	parts := strings.SplitN(model, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("pi seam: model override must be provider/model, got %q", model)
	}
	return &session.ModelRef{Provider: parts[0], ID: parts[1]}, nil
}
