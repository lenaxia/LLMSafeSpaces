// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/secrets"
)

// The opencode 2.x route surface (the 2.4.5 port, #2234). Every method
// here targets a /api/* route that exists only on the 2.x HttpApi — the
// corresponding 1.18.x route where one exists is noted per method. All
// wire shapes are pinned by the live spike capture
// (docs/migration/opencode-2.4.5-port-spike.md; bodies under
// /tmp/opencode/port-245-spike/capture on the spike pod) and by the spec
// fixture testdata/openapi-2.4.5.json. Callers must gate on
// Capabilities.ServerGenerationV2 — against a 1.18.x server every route
// here degrades into the web-app HTML catch-all (200 text/html) or a 405,
// never a clean 404 (spike §1), so the routes are generation-checked, not
// status-code-checked.

// SessionInfoV2 is the 2.x Session.Info record. Unlike V1 there is no
// `status` field: turn state is `outcome` (set after a turn:
// "succeeded" | "failed" | "interrupted") plus the time markers — busy is
// the last execution start, idle the last execution end.
type SessionInfoV2 struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectID"`
	// ParentID is the subagent child's parent session (the 2.4.5 spec's
	// Session.Info.parentID; absent on a top-level session). The row
	// mapping carries it so the platform's session_index parent link —
	// the sidebar's nesting key — is written on 2.x pods too.
	ParentID string  `json:"parentID,omitempty"`
	Title    string  `json:"title"`
	Outcome  string  `json:"outcome,omitempty"`
	Cost     float64 `json:"cost"`
	// Model is the row's model field (the recorded 2.4.5 spec's
	// Session.Info.model — a Model.Ref): the session's CURRENT model —
	// the apply's own landing place (POST /api/session/:sid/model
	// writes it), absent on a session no apply ever landed on (the
	// recorded fresh-row shape). The DEDICATED model read's 2.x row
	// arm consumes it (sessionModelRefV2 — the fresh-spawn stamp
	// surface); the adapter's row MAPPING deliberately leaves
	// Session.Model nil (sessionFromInfoV2's anti-fabrication posture:
	// a LIST/row read never fabricates the per-session model).
	Model  *V2ModelInMessage `json:"model,omitempty"`
	Tokens *struct {
		Input  int64 `json:"input"`
		Output int64 `json:"output"`
	} `json:"tokens"`
	Time struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
		Busy    int64 `json:"busy,omitempty"`
		Idle    int64 `json:"idle,omitempty"`
	} `json:"time"`
	Location *struct {
		Directory string `json:"directory"`
	} `json:"location"`
}

// SessionListPageV2 is one page of GET /api/session. The 2.x list is
// CURSOR-paginated in the body (V1's X-Next-Cursor header is gone);
// the default page is 50 sessions (spike-observed — V1 silently capped
// at 100). Cursor is an opaque base64 blob; pass it back as `cursor`.
type SessionListPageV2 struct {
	Sessions []SessionInfoV2 `json:"data"`
	Cursor   struct {
		Previous string `json:"previous"`
		Next     string `json:"next"`
	} `json:"cursor"`
}

// ActiveSessionV2 is one entry of the active map — the 2.x busy truth.
// Only RUNNING sessions appear; absence = idle. The V1 five-value
// vocabulary (busy/retry/error/compacting/idle) collapses to presence
// here plus the session.execution.* event stream.
type ActiveSessionV2 struct {
	Type string `json:"type"`
}

// InboxItemV2 is one inbox entry — the response shape of a 2.x prompt
// (and of a compact request). type is "user" for prompts, "compaction"
// for compactions.
type InboxItemV2 struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Type      string `json:"type"`
	Time      struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Delivery string `json:"delivery,omitempty"`
}

// v2ErrorBody is the 2.x typed error envelope: {"_tag": "...", ...}.
// The _tag discriminant replaces V1's text-matching error
// classification (spike §3: SessionNotFoundError, InvalidRequestError,
// ConflictError).
type v2ErrorBody struct {
	Tag      string `json:"_tag"`
	Message  string `json:"message"`
	Kind     string `json:"kind,omitempty"`
	Resource string `json:"resource,omitempty"`
}

// classifyV2Error turns a >=400 response into the platform's typed
// errors where the 2.x tag discriminates: a SessionNotFoundError body
// maps to agent.SessionNotFoundError (the shared V1/V2 verdict,
// #1340's unification); everything else stays a plain status error
// with the tag in the text for diagnosability (the 2.x error bodies
// are readable by design — the empty-499 class is gone). Every
// verdict rides v2StatusError so arms can branch on the HTTP status
// (the 404-authoritative-empty contract, the definitive-4xx
// fail-fast posture) without parsing error text — the verdict's text
// and type chain (errors.Is/As) are unchanged.
//
// A 400 rejecting the sessionID PATH PARAM (isForeignSessionIDRejection)
// is the same definitive verdict: the harness can never hold that id
// (session-antientropy S1 — the 32-hex pi-format rows a 2.x pod answers
// "Expected a string starting with \"ses\"" for, which a by-ID probe
// otherwise defers forever). The status stays 400 on the carrier.
func classifyV2Error(op string, statusCode int, body []byte) error {
	base := fmt.Errorf("%s returned %d: %s", op, statusCode, truncateForError(string(body)))
	var tagErr v2ErrorBody
	if len(body) > 0 && json.Unmarshal(body, &tagErr) == nil {
		if tagErr.Tag == "SessionNotFoundError" || isForeignSessionIDRejection(statusCode, tagErr) {
			return &v2StatusError{status: statusCode, err: &agent.SessionNotFoundError{Err: base}}
		}
	}
	return &v2StatusError{status: statusCode, err: base}
}

// isForeignSessionIDRejection reports whether a 2.x error is the
// schema rejection of the sessionID path parameter — recorded live on
// 2.5.1 as 400 {"_tag":"InvalidRequestError","message":"Expected a
// string starting with \"ses\"\n  at [\"sessionID\"]","kind":"Params"}.
// All three parts must match: an InvalidRequestError on a body field
// (kind Payload), a query field (kind Query) or another path param is
// a caller bug, never a not-found verdict.
func isForeignSessionIDRejection(statusCode int, e v2ErrorBody) bool {
	return statusCode == http.StatusBadRequest &&
		e.Tag == "InvalidRequestError" &&
		e.Kind == "Params" &&
		strings.HasSuffix(strings.TrimSpace(e.Message), `at ["sessionID"]`)
}

// v2StatusError carries the HTTP status behind a classified 2.x
// verdict. Error and Unwrap delegate to the classified error, so the
// caller-visible text and the typed-verdict chain (errors.Is/As on
// agent.SessionNotFoundError, the conflict wrapper) are exactly what
// classifyV2Error produced before the carrier existed.
type v2StatusError struct {
	status int
	err    error
}

func (e *v2StatusError) Error() string { return e.err.Error() }
func (e *v2StatusError) Unwrap() error { return e.err }

// v2StatusIs reports whether err's classified 2.x verdict carries
// exactly code (the arms' status branches: 404 authoritative-empty,
// the definitive-4xx fail-fast). Unwrap chains (errV2Conflict, the
// plain fmt.Errorf wraps) resolve through errors.As.
func v2StatusIs(err error, code int) bool {
	var se *v2StatusError
	return errors.As(err, &se) && se.status == code
}

// v2DefinitiveStatus reports the HTTP status when err is a
// classified 2.x verdict in the definitive (non-retryable) class —
// a 4xx OTHER than 409 (the credential arm's own conflict signal,
// which the replace ladder owns). 0 otherwise: transport failures,
// 5xx answers, and 409s are retryable. The V1 arm's posture, carried
// across generations: a definitive client error never re-drives the
// wire.
func v2DefinitiveStatus(err error) int {
	var se *v2StatusError
	if errors.As(err, &se) && se.status >= 400 && se.status < 500 && se.status != http.StatusConflict {
		return se.status
	}
	return 0
}

// truncateForError bounds error-body text.
func truncateForError(s string) string {
	const max = 512
	if len(s) > max {
		return s[:max]
	}
	return s
}

// doV2 issues one JSON request against a 2.x route with the standard
// basic auth; on success it decodes the {data: …} envelope into out.
// method/path/body/Out are the request; op names the operation for
// error text. sessionID, when non-empty, is validated before URL
// interpolation (these methods are reachable with caller-supplied IDs
// from the API proxy path — same discipline as V1 Abort).
func (c *Client) doV2(ctx context.Context, method, op string, body []byte, out any) error {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	} else {
		rdr = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, op, rdr)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	if out == nil {
		return nil
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &envelope); err != nil {
		return fmt.Errorf("decode %s response: %w", op, err)
	}
	if len(envelope.Data) == 0 {
		return fmt.Errorf("decode %s response: no data envelope", op)
	}
	if err := decodeStrict(bytes.NewReader(envelope.Data), out); err != nil {
		return fmt.Errorf("decode %s data: %w", op, err)
	}
	return nil
}

// SessionCreateV2 creates a session (POST /api/session, body {title?}).
// 2.x only — V1's POST /session 405s. The create is idempotent by body
// id on 2.x (id omitted here: the server assigns ses_* IDs).
//
// An empty title OMITS the key (tsk-spurious-wagon-types): the pinned
// 2.x binary's runner auto-generates a title after the first exchange
// ONLY while the stored title is undefined or the "New session - <ISO>"
// default; an explicit {"title": ""} is stored verbatim, disarms the
// title agent, and leaves every untitled session "" forever.
func (c *Client) SessionCreateV2(ctx context.Context, title string) (*SessionInfoV2, error) {
	body := map[string]string{}
	if title != "" {
		body["title"] = title
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal 2.x session-create body: %w", err)
	}
	var info SessionInfoV2
	if err := c.doV2(ctx, http.MethodPost, c.baseURL+"/api/session", payload, &info); err != nil {
		return nil, err
	}
	if info.ID == "" {
		return nil, fmt.Errorf("2.x session-create response lacks id")
	}
	return &info, nil
}

// SessionGetV2 fetches one session (GET /api/session/:id). A
// well-formed-but-missing ID is a typed 404; a malformed ID is a 400
// (spike §3) that classifyV2Error also reads as not-found when the
// sessionID param is what the schema rejected (S1).
func (c *Client) SessionGetV2(ctx context.Context, sessionID string) (*SessionInfoV2, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	var info SessionInfoV2
	if err := c.doV2(ctx, http.MethodGet, c.baseURL+"/api/session/"+sessionID, nil, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// SessionListV2 lists sessions (GET /api/session, first page — 50 rows
// by default; pass cursor for subsequent pages). Unlike V1's silent
// 100-row cap, exhaustion is observable: an empty Next cursor ends the
// walk. 2.x only.
func (c *Client) SessionListV2(ctx context.Context, cursor string) (*SessionListPageV2, error) {
	url := c.baseURL + "/api/session"
	if cursor != "" {
		url += "?cursor=" + cursor
	}
	var page SessionListPageV2
	// doV2 decodes {data}; the list's cursor rides the envelope's top
	// level, so decode the full page here instead.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session: build request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session (2.x): %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error("GET /api/session (2.x)", resp.StatusCode, errBody)
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 64<<20), &page); err != nil {
		return nil, fmt.Errorf("decode 2.x session list: %w", err)
	}
	return &page, nil
}

// SessionActiveV2 returns the active (running) session map (GET
// /api/session/active). Only running sessions appear; absence = idle.
// This is the 2.x replacement for V1's GET /session/status and its
// five-value vocabulary: "retry"/"error" distinctions move to the
// session.execution.* + session.retry.scheduled events.
func (c *Client) SessionActiveV2(ctx context.Context) (map[string]ActiveSessionV2, error) {
	var active struct {
		Data map[string]ActiveSessionV2 `json:"data"`
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/session/active", nil)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session/active: build request: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/session/active: %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, classifyV2Error("GET /api/session/active", resp.StatusCode, errBody)
	}
	if err := decodeStrict(io.LimitReader(resp.Body, 1<<20), &active); err != nil {
		return nil, fmt.Errorf("decode 2.x active map: %w", err)
	}
	return active.Data, nil
}

// getSessionStatusesV2 is GetSessionStatuses' 2.x arm (construction-time
// dispatch, never a wire probe): the active map (GET /api/session/active)
// rendered as the id → status-word registry the seam's consumers classify
// through. The 2.x route is PRESENCE-ONLY — a session present in the map
// is running, ABSENCE = idle (the portRoutes row for /session/status →
// /api/session/active); the V1 five-value vocabulary's retry/error/
// compacting distinctions re-derive from the session.execution.* event
// stream on the consumers that need them, not from a registry read. The
// entry's type word is carried VERBATIM: present-but-not-"idle" is the
// conservative live verdict in every consumer's vocabulary table, so a
// future type value degrades safe (never a manufactured idle).
func (c *Client) getSessionStatusesV2(ctx context.Context) (map[string]string, error) {
	active, err := c.SessionActiveV2(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(active))
	for sid, entry := range active {
		out[sid] = entry.Type
	}
	return out, nil
}

// SessionRenameV2 renames a session (PATCH /api/session/:id, body
// {title}) → 204. V1's POST-and-ignore rename is gone; PATCH is real on
// both generations (the V1 loopback already used PATCH).
func (c *Client) SessionRenameV2(ctx context.Context, sessionID, title string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return fmt.Errorf("marshal 2.x rename body: %w", err)
	}
	return c.doV2(ctx, http.MethodPatch, c.baseURL+"/api/session/"+sessionID, payload, nil)
}

// SessionDeleteV2 deletes a session (DELETE /api/session/:id). 2.x
// answers 204 on hit and 404-with-typed-SessionNotFoundError on miss
// (spike-verified on the 2.4.5 release binary) — the miss is classified
// idempotent-success exactly like V1's DELETE /session/:id 404 rule
// (#2176): deleting an absent session is a no-op, not an error. The
// sessionID-param 400 (an id the harness can never hold, S1) is the
// same miss. Transport failures and 5xx answers stay errors. Note
// the delete is not a hard purge (rows persist in the DB; spike §7).
func (c *Client) SessionDeleteV2(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	op := "DELETE /api/session/" + sessionID + " (2.x)"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+"/api/session/"+sessionID, nil)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var tagErr v2ErrorBody
		tagged := len(errBody) > 0 && json.Unmarshal(errBody, &tagErr) == nil
		if tagged && resp.StatusCode == http.StatusNotFound && tagErr.Tag == "SessionNotFoundError" {
			return nil // idempotent miss (#2176 rule)
		}
		if tagged && isForeignSessionIDRejection(resp.StatusCode, tagErr) {
			return nil // an id the harness can never hold: the same miss (S1)
		}
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	return nil
}

// AbortV2 interrupts a session's current turn (POST
// /api/session/:id/interrupt — the 2.x rewrite's restored interrupt
// surface, operationId session.interrupt; the V1 /session/:id/abort
// route group is deleted → 405). No request body; 200 answers
// {"interrupted":bool}. 404 keeps the V1 arm's typed not-found verdict
// (#2190: aborting an absent session classifies for the #1663
// near-miss clause).
func (c *Client) AbortV2(ctx context.Context, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	op := "POST /api/session/" + sessionID + "/interrupt (2.x)"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/interrupt", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := fmt.Errorf("%s returned %d: %s", op, resp.StatusCode, strings.TrimSpace(string(errBody)))
		if resp.StatusCode == http.StatusNotFound {
			return &agent.SessionNotFoundError{Err: err}
		}
		return err
	}
	return nil
}

// CompactV2 requests a compaction (POST /api/session/:id/compact, body
// {} — the 2.x route that retires the V1 /summarize workaround, #2145).
// The response is an INBOX item (type "compaction") delivered through
// the session's inbox — not a completed summary: the compaction runs as
// a turn (events session.compaction.started → .delta → .ended|.failed;
// the failure path was live-captured in the spike). The summarizer is
// the session's model — set it first via the model route when a
// specific one is wanted; there is no providerID/modelID body anymore.
func (c *Client) CompactV2(ctx context.Context, sessionID string) (*InboxItemV2, error) {
	if err := validateSessionID(sessionID); err != nil {
		return nil, err
	}
	var item InboxItemV2
	if err := c.doV2(ctx, http.MethodPost, c.baseURL+"/api/session/"+sessionID+"/compact", []byte("{}"), &item); err != nil {
		return nil, err
	}
	return &item, nil
}

// ListModelsV2 fetches the model catalog (GET /api/model — the 2.x
// replacement for V1 GET /provider + /config/providers, the exact
// surface 1.19.5 broke). Returns the raw JSON body: the 2.x shape is
// {location, data: [Model.Info]} — a DIFFERENT document than V1's
// {connected, all} — so the 2.x arms parse it through
// parseModelCatalogV2 / parseModelCatalogContractV2
// (provider_catalog.go), never the V1 parsers.
func (c *Client) ListModelsV2(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/model", nil)
	if err != nil {
		return nil, fmt.Errorf("build GET /api/model: %w", err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET /api/model: %w", err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /api/model returned %d: %s", resp.StatusCode, string(errBody))
	}
	return io.ReadAll(io.LimitReader(resp.Body, providerCatalogReadLimit))
}

// credentialAttemptTimeout bounds one credential-stage attempt.
const credentialAttemptTimeout = 5 * time.Second

// setAuthV2 is setAuth's 2.x arm: the provider credential through the
// 2.x credential CRUD (CreateCredentialV2 — POST /api/credential).
// The translation preserves the V1 verb's contract: stage the
// credential idempotently, RETRY transient failures (the same
// retryWithBackoff posture), fail fast on definitive 4xx. A 409 (the
// provider's entry already exists — a re-push) takes the replace
// path: DELETE + POST again — the 2.x CRUD has no value-update route
// (PATCH /api/credential/{id} is label-only), so delete-and-recreate
// is the overwrite translation.
func (c *Client) setAuthV2(ctx context.Context, p secrets.LLMProviderData) error {
	value := credentialValueV2{Type: "key", Key: p.APIKey}
	if p.BaseURL != "" {
		value.Metadata = map[string]string{"baseURL": p.BaseURL}
	}
	body, err := json.Marshal(credentialCreateV2{
		ID:            p.Slug,
		IntegrationID: p.Slug,
		Label:         p.Slug,
		Value:         value,
		Activate:      true,
	})
	if err != nil {
		return fmt.Errorf("marshal credential payload for %s: %w", p.Slug, err)
	}
	return c.retryWithBackoff(ctx, 3, 1*time.Second, func(attempt int) error {
		// Per-attempt bound (the 1.x arm's 5s): a stalled credential
		// route must not hold the stager for the client's full timeout
		// on every attempt (TestApplyBatch_AnchorSurvivesStalledStageCredentials).
		reqCtx, cancel := context.WithTimeout(ctx, credentialAttemptTimeout)
		defer cancel()
		cerr := c.CreateCredentialV2(reqCtx, body)
		if cerr == nil {
			return nil
		}
		var conflict *errV2Conflict
		if errors.As(cerr, &conflict) {
			// The replace path: remove the stale entry, recreate with
			// the fresh key. Both calls carry the same 4xx-fail-fast
			// classification as the create.
			if derr := c.DeleteCredentialV2(reqCtx, p.Slug); derr != nil {
				return failFastV2(fmt.Errorf("credential replace (2.x) for %s: %w", p.Slug, derr), p.Slug, attempt)
			}
			if rerr := c.CreateCredentialV2(reqCtx, body); rerr != nil {
				return failFastV2(fmt.Errorf("credential replace (2.x) for %s: %w", p.Slug, rerr), p.Slug, attempt)
			}
			return nil
		}
		werr := fmt.Errorf("POST /api/credential (attempt %d) for %s: %w", attempt, p.Slug, cerr)
		return failFastV2(werr, p.Slug, attempt)
	})
}

// failFastV2 keeps the V1 arm's fail-fast posture across generations
// (the review's round-0 finding): a definitive non-409 4xx verdict —
// create or replace path — wraps nonRetryableError so
// retryWithBackoff stops after this attempt (no backoff stall, no
// duplicate failing POSTs). The wrapped error's own text is
// preserved verbatim (nonRetryableError delegates to its cause);
// retryable classes (transport, 5xx, a repeat 409) pass through
// untouched.
func failFastV2(err error, provider string, attempt int) error {
	if code := v2DefinitiveStatus(err); code != 0 {
		return &nonRetryableError{provider: provider, statusCode: code, attempt: attempt, cause: err}
	}
	return err
}

// --- The #2269 verbs' V2 route arms (credential, config, reload) ----

// credentialCreateV2 is the POST /api/credential body — the 2.x
// replacement for V1's PUT /auth/:providerID (Credential.CreateInput,
// openapi-2.4.5: {id?, integrationID, label?, value, activate?}).
// The port's mapping: the provider slug keys the entry — id and
// integrationID both carry it (a DETERMINISTIC id keeps a re-push
// stable; integrationID is the provider the credential unlocks),
// value is Credential.Key {type:"key", key, metadata?} (V1's
// {type:"api", key, metadata} — same key, renamed type word, the
// metadata carries the custom baseURL exactly as before), and
// activate mirrors V1's last-write-wins: the pushed credential is
// the active one for its integration.
type credentialCreateV2 struct {
	ID            string            `json:"id"`
	IntegrationID string            `json:"integrationID"`
	Label         string            `json:"label"`
	Value         credentialValueV2 `json:"value"`
	Activate      bool              `json:"activate"`
}

type credentialValueV2 struct {
	Type     string            `json:"type"` // "key"
	Key      string            `json:"key"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// errV2Conflict marks a 2.x 409 (ConflictError) so the credential
// arm's create-or-replace translation can branch on it.
type errV2Conflict struct {
	op  string
	err error
}

func (e *errV2Conflict) Error() string { return e.err.Error() }
func (e *errV2Conflict) Unwrap() error { return e.err }

// CreateCredentialV2 posts one credential (POST /api/credential, the
// setAuth replacement). A 409 wraps errV2Conflict: the entry exists —
// the caller (setAuthV2) decides the replace path (the 2.x CRUD has
// no value-update route: PATCH /api/credential/{id} is label-only).
func (c *Client) CreateCredentialV2(ctx context.Context, body []byte) error {
	op := "POST /api/credential"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/credential", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		err := classifyV2Error(op, resp.StatusCode, errBody)
		if resp.StatusCode == http.StatusConflict {
			return &errV2Conflict{op: op, err: err}
		}
		return err
	}
	return nil
}

// DeleteCredentialV2 removes one credential (DELETE
// /api/credential/{credentialID}). A 404 is success — the idempotent
// remove (nothing there to clear).
func (c *Client) DeleteCredentialV2(ctx context.Context, credentialID string) error {
	op := "DELETE /api/credential/" + credentialID
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+"/api/credential/"+credentialID, nil)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	return nil
}

// ReloadLocationV2 is DisposeInstance's 2.x arm (POST
// /api/location/reload → 204, operationId "Reload configuration").
// The #2269 port decision, now made: V1's instance dispose existed to
// invalidate the instance state caches so freshly staged auth.json
// was picked up; 2.x replaced instances with locations, and the
// reload arm is the configuration re-read — the same job. The
// portRoutes row carries the decision.
func (c *Client) ReloadLocationV2(ctx context.Context) error {
	op := "POST /api/location/reload"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/location/reload", http.NoBody)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	return nil
}

// PatchConfigV2 is PatchConfig's 2.x arm (PATCH
// /api/experimental/config — the portRoutes row for PATCH
// /global/config; the read side is GET /api/config). The 2.x route's
// schema (Config.Patch) is a NARROW document: {shell?, agents?:
// {<title>: {model?: ModelShort|null}}} with additionalProperties
// false — the V1 route's open {model: "provider/model"} map does not
// pass verbatim. The translation this arm owns:
//
//	{"model": "prov/model"}  →  {"agents": {"build": {"model": "prov/model"}}}
//	{"shell": "..."}         →  {"shell": "..."}   (a Config.Patch native key)
//
// The V1 `model` key set the global default model; on 2.x the default
// model IS the build agent's model (agents.build.model, ModelShort —
// the "providerID/modelID" string shape). Any OTHER key is a LOUD
// refusal: the 2.x route would 400 it anyway, and silently dropping a
// config write is the exact never-landed class this port exists to
// end.
func (c *Client) PatchConfigV2(ctx context.Context, config map[string]any) error {
	patch := map[string]any{}
	for k, v := range config {
		switch k {
		case "model":
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("PATCH /api/experimental/config: the model key must be a \"provider/model\" string, got %T", v)
			}
			patch["agents"] = map[string]any{
				"build": map[string]any{"model": s},
			}
		case "shell":
			patch["shell"] = v
		default:
			return fmt.Errorf("PATCH /api/experimental/config: config key %q has no 2.x mapping (Config.Patch carries only shell + agents.<title>.model) — refusing to silently drop it", k)
		}
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("PATCH /api/experimental/config: marshal: %w", err)
	}
	op := "PATCH /api/experimental/config"
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, c.baseURL+"/api/experimental/config", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(agentd.AuthUsername, c.password)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _, _ = io.Copy(io.Discard, resp.Body); _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return classifyV2Error(op, resp.StatusCode, errBody)
	}
	return nil
}
