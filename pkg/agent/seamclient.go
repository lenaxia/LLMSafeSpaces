// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

// seamclient.go — the harness-keyed client seam for the pod-side MCP
// tool surface (#2174/#2164 scope 5). The AgentConfigWriter ruling
// (agentconfig.go) applied to the CLIENT side: platform code
// (cmd/workspace-agentd's MCP tools) holds the SeamClient interface;
// the concrete client is constructed at ONE harness-selection point
// (analogous to registering a database driver) — harness "opencode"
// (and the mixed-fleet default) gets the opencode loopback client,
// harness "pi" gets the pi bridge client. No call site may construct
// either concrete type itself.
//
// Method set: exactly the surface the MCP tools consume — session
// lifecycle (create/rename/delete/list/read/metadata), message
// delivery (send, abort, compact), catalog (models, per-model info),
// busy truth (statuses), and the notifier's lineage facts
// (ContractSessionList). Anything a tool does not need stays off the
// interface; anything a new tool needs lands here, not in a concrete
// type reached around the seam.
//
// Types: SessionSummary / SendResult / ImageAttachment / ModelInfo are
// canonical HERE (not in either arm's package) because the interface
// references them and both arms must compile against the same
// definitions; pkg/agent/opencode re-exports them as type aliases so
// existing consumers see zero churn. Raw-body methods
// (SessionListRaw / SessionMessagesRaw) return the ARM'S OWN honest
// shape — a pi pod is honestly a pi pod; the opencode arm serves
// opencode's V1 wire bodies verbatim, the pi arm marshals its typed
// view. Callers that must parse the body uniformly use
// ContractSessionList, whose parse lives inside the arm.

import (
	"context"
	"errors"

	"github.com/lenaxia/llmsafespaces/pkg/session"
)

// ErrSeamUnsupported is the typed unsupported verdict: the harness the
// seam selected has no such verb, and the caller must surface that
// LOUD (the compact tool's failure wording names the harness), never
// probe a wrong-shaped surface to fish for one. Distinct from a 404 —
// a 404 means "the thing you addressed is absent"; this means "this
// harness never had the operation at all".
var ErrSeamUnsupported = errors.New("harness does not support this operation")

// SeamClient is the pod-side harness seam: the MCP tools' whole
// interface to the workspace's agent runtime. Implementations:
//   - pkg/agent/opencode.Client (the loopback client — the opencode
//     arm; compile-time asserted in that package)
//   - pkg/agent/pi's bridge client (the pi arm)
//
// Thread-safety: implementations must be safe for concurrent use
// (both arms are: each call is an independent HTTP round trip).
//
// Error contract (#2190): session-addressed verbs (rename, send,
// message reads/counts, context count, summarize, abort, and the
// platform-indexed archive/delete twins) declare the definitive
// not-found verdict by wrapping agent.ErrSessionNotFound — callers
// classify with errors.Is(err, ErrSessionNotFound), NEVER by
// inspecting error text (string-matched classification rots as error
// shapes change). Exists answers (false, nil); delete is idempotent;
// and a 404 on a non-session-addressed surface (the session LIST, a
// trigger/board automation lookup) is NOT a not-found verdict and
// must never carry the sentinel.
type SeamClient interface {
	// SessionCreate spawns a new session (title optional, "" = none)
	// and returns the harness-minted session id.
	SessionCreate(ctx context.Context, title string) (string, error)

	// SessionRename sets a session's title.
	SessionRename(ctx context.Context, sessionID, title string) error

	// SessionDelete removes a session (idempotent: deleting an absent
	// session is not an error).
	SessionDelete(ctx context.Context, sessionID string) error

	// SessionSend delivers one user message and returns the completed
	// assistant turn (the opencode V1 contract is synchronous; a busy
	// session queues at the boundary and answers at the turn's end —
	// callers must never AWAIT a send to a session whose turn is
	// waiting on them). model is the "provider/model" override ("" =
	// session default); images are raw bytes the arm renders onto its
	// own wire.
	SessionSend(ctx context.Context, sessionID, text, model string, images []ImageAttachment) (*SendResult, error)

	// SessionList returns the typed session rows (title/slug aliasing
	// material included).
	SessionList(ctx context.Context) ([]SessionSummary, error)

	// SessionListRaw returns the arm's own session-list body — the
	// session_list tool's output contract. Shape is arm-honest.
	SessionListRaw(ctx context.Context) ([]byte, error)

	// SessionMessagesRaw returns one page of a session's transcript,
	// arm-honest body, plus the next cursor ("" = no more pages).
	SessionMessagesRaw(ctx context.Context, sessionID string, limit int, cursor string) ([]byte, string, error)

	// SessionExists is the by-ID existence probe.
	SessionExists(ctx context.Context, sessionID string) (bool, error)

	// SessionMessageCount counts persisted messages.
	SessionMessageCount(ctx context.Context, sessionID string) (int, error)

	// SessionContextCount counts in-context messages. Arms with no
	// in-context accounting answer 0 (the established unknown
	// encoding, never an error).
	SessionContextCount(ctx context.Context, sessionID string) (int, error)

	// SessionPromptTokens reports the session's prompt token usage.
	// Arms without a cheap truthful read answer 0 (unknown, per the
	// SessionContextCount posture).
	SessionPromptTokens(ctx context.Context, sessionID string) int64

	// SessionSummarize compacts a session. Arms with no compaction
	// verb return a typed unsupported error — the compact tool fails
	// LOUD, never a silent 404-shaped probe of a wrong harness.
	SessionSummarize(ctx context.Context, sessionID, providerID, modelID string) error

	// SessionCompactionCapable reports whether the arm has a compaction
	// verb AT ALL. The compact tool asks BEFORE its busy branch: a busy
	// session on an incapable arm must refuse at call time — the
	// detached run-at-boundary fire cannot surface the typed verdict
	// after "scheduled" already answered, and the 2026-12-07
	// claret-persimmon finding showed exactly that lie (the tool
	// scheduled a compaction that could never run; the refusal drowned
	// in a sidecar WARN).
	SessionCompactionCapable() bool

	// Abort cancels a session's in-flight turn, preserving queued
	// input per the platform's non-destructive contract.
	Abort(ctx context.Context, sessionID string) error

	// GetSessionStatuses maps session id → harness status word (the
	// busy vocabulary's source of record for caller-identity
	// resolution). Empty map = no busy evidence, never a guess.
	GetSessionStatuses(ctx context.Context) (map[string]string, error)

	// AvailableModels lists the workspace's model catalog.
	AvailableModels(ctx context.Context) ([]session.ModelInfo, error)

	// ModelInfo returns one model's catalog view (nil when absent).
	ModelInfo(ctx context.Context, providerID, modelID string) (*ModelInfo, error)

	// ModelCapabilities returns the per-provider, per-model capability
	// catalog (list_models' vision join). Arms without a capability
	// signal return an empty map, never an error — the name catalog
	// stands alone (#1307: unknown is never flattened into false).
	ModelCapabilities(ctx context.Context) (map[string]map[string]ModelInfo, error)

	// ContractSessionList returns the platform's session rows
	// (ParentID included — the subscription-lineage surface). The
	// parse of an arm's raw body lives INSIDE the arm; workspaceID
	// stamps the returned rows.
	ContractSessionList(ctx context.Context, workspaceID string) ([]session.Session, error)

	// --- Workflow executor (#2176/#2164 scope 7) ---
	//
	// The workflow/routine/trigger executor's agent-node verbs — the
	// surface execAgentNode consumes. Same ruling as the MCP set above:
	// the executor is a seam CONSUMER, its needs land on the interface,
	// never on a concrete type reached around the seam.

	// SessionSendAgent delivers one workflow agent-node turn and
	// returns its completed assistant exchange: the executor's
	// synchronous send. agent is the dispatch's named agent (opencode's
	// agentID; "" = the default dispatch); dedupeKey is the
	// execution-derived #1327 harness message id ("" = keyless — the
	// mixed-fleet compat shape).
	//
	// A harness message id is one the harness UPSERTS on repetition
	// (opencode's messageID), bounding the transcript to one message
	// per logical execution across the engine's retries. Arms whose
	// harness has no client-supplied message-id concept deliver
	// keyless (documented deviation): the transcript cardinality bound
	// is then the caller's retry policy.
	//
	// Arms whose harness has no named-agent concept refuse a non-empty
	// agent (typed error) rather than silently dropping the name — the
	// silent persona-less fallback the A8 pre-validation exists to
	// prevent; the wired path reaches the send only after the
	// AgentNames gate has refused named dispatches on such arms.
	//
	// The caller's context is the ONLY bound (no arm-side hard cap):
	// the executor drives node timeouts on this call, and the
	// board-worker charter delivery rides a 2-hour bound whose first
	// turn legitimately outlives any default send cap.
	//
	// A session the harness reports gone fails with an error wrapping
	// ErrSessionNotFound (the typed definitive not-found verdict). A
	// success-status response the arm cannot strictly decode fails
	// with an error wrapping ErrTurnUnparseable (the leg-10 drift
	// class — a deterministic output failure, never phantom output);
	// an HTTP status verdict fails with the typed HTTPStatusError.
	SessionSendAgent(ctx context.Context, sessionID, text, agent, dedupeKey string) (*AgentTurn, error)

	// AgentNames resolves the harness's named-agent registry — the A8
	// pre-validation source for agent-node dispatches: the set of names
	// the harness would honor on a message (a dispatch naming anything
	// else is agent_not_found, never a silent default-agent fallback).
	//
	// A non-nil error is a probe failure (transport, non-200, drift) —
	// the caller fails the node agent_list_failed. A harness with NO
	// named-agent concept returns (nil, ErrSeamUnsupported): every
	// non-empty agent name is then agent_not_found BY CONSTRUCTION (a
	// permanent verdict about the harness, distinct from a probe that
	// could not read a registry that exists). The empty name needs no
	// resolution and never consults this method.
	AgentNames(ctx context.Context) (map[string]struct{}, error)

	// SessionSetModel applies one model ref to a LIVE session — the
	// dispatch's model-apply step (design 0077 §5.1: the board spawner's
	// resolved story ref, and any pre-dispatch model selection). The ref
	// is the harness-agnostic {id, provider} pair; WIRE SHAPING HAPPENS
	// INSIDE THE ARM (opencode's providerID-keyed session-model POST,
	// pi's set_model bridge command — Rule 12: the call site never
	// renders a harness wire). The apply must PRECEDE the session's
	// first delivery (the model must precede the charter).
	//
	// Arms whose harness has no live model surface, and refs the harness
	// cannot honor (pi REQUIRES the provider half — an unqualified flat
	// ref refuses typed), return an error the caller renders as the
	// model_apply_failed verdict — never a silent no-op that leaves the
	// session unmodeled.
	SessionSetModel(ctx context.Context, sessionID string, ref ModelRefWire) error

	// SessionModelStamp reads back one session's CURRENT model — the
	// harness's OWN answer to "what model does this session BOOT with"
	// (the transcript/model-stamp surface: opencode's session-row model
	// object, pi's live get_state fold). The spawn path's stamp
	// verification reads it (design 0080 class 5 — the #2348
	// neighborhood's permanent guard): the apply SUCCEEDING is not the
	// truth about what the child boots — a harness that accepted the
	// set while the child's model resolution failed (#2348's uid-1000
	// config-link class) mints a born-model-blind session under a green
	// apply. Arms answer the harness's truth; a nil ref with a nil error
	// is the harness reporting NO model on the stamp surface (the
	// caller refuses — unverified is never a pass); an error is a probe
	// failure (fail-loud — an unvalidatable read is never a pass).
	SessionModelStamp(ctx context.Context, sessionID string) (*SessionModelRef, error)
}

// ModelRefWire is the harness-agnostic model ref the dispatch carries
// to SessionSetModel — the spec's `model` key rendered as {id,
// provider} (the abiv1.ModelRef shape; the persisted-selection split —
// provider is the text before the FIRST "/", the models_handler
// convention). Zero provider = a bare flat id (arms that require the
// provider half refuse it typed).
type ModelRefWire struct {
	ID       string
	Provider string
}

// SeamArmReporter is the OPTIONAL observability surface a SeamClient
// arm exposes to name its own harness arm (#2192, epic #2164 Am. 10
// — the statusz seam-routing block's mcp:seam-routed leg). The leg
// constructs the client through the ONE seam selection point
// (cmd/workspace-agentd seam_client.go — the same construction every
// MCP-surface call site holds) and type-asserts this interface to
// learn which arm the seam ACTUALLY selected, comparing it against
// the harness the pod reports: a seam that stopped routing per
// harness (the pre-#2175 opencode-only shape) selects the wrong arm
// and the leg flips — the born-red routing-regression observability,
// never a second routing table. Implementations must be safe for
// concurrent use and never perform I/O.
type SeamArmReporter interface {
	SeamArm() string
}

// SessionSummary is the typed session-list entry. Only the fields the
// MCP tools consume are modeled; arms leave unknown fields zero
// rather than guessing. Slug is the harness-native alias layer
// (title-or-slug resolution, design 0066) — never an id.
type SessionSummary struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Agent   string `json:"agent"`
	Version string `json:"version"`
	// Slug is the harness-native adjective-noun name (opencode emits
	// one per session). Design 0066 treats it as ALIAS-layer material
	// — never an id; it resolves requests, never persists.
	Slug string `json:"slug"`
	// Model is the session's current model selection. Arms that can
	// resolve it without a live child (opencode's session rows, the
	// pi arm's transcript fold) set it; arms with no cheap truthful
	// read leave it nil (unknown, never guessed).
	Model *SessionModelRef `json:"model"`
	Time  struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
	Tokens *struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Summary *struct {
		Additions int64 `json:"additions"`
		Deletions int64 `json:"deletions"`
		Files     int64 `json:"files"`
	} `json:"summary"`
}

// SessionModelRef is the model selection a SessionSummary row carries.
// The wire shape is opencode's V1 session-row model object (id /
// providerID), decoded verbatim by the opencode arm and constructed by
// arms whose rows derive it from their own truth.
type SessionModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}

// ImageAttachment is one image bound for a message. Data is the raw
// bytes; the arm renders its own wire encoding (data URL, prompt
// command image, ...).
type ImageAttachment struct {
	Filename string
	MIME     string
	Data     []byte
}

// SendResult is the parsed synchronous send response.
//
// PartTypes and NonTextExcerpt exist for the no-text failure path
// (#1598 ask 4): a response whose parts carry no text must be
// diagnosable from the tool error alone, so the seam preserves every
// part's type in wire order plus a bounded excerpt of the first
// non-text part that carried text (reasoning blocks do). They are
// diagnostics, never success payload — callers may ignore them on the
// text-bearing path. Arms without part-level wire shapes leave them
// zero.
type SendResult struct {
	MessageID string
	ModelID   string
	Text      string
	// PartTypes lists every response part's type in wire order,
	// including text parts.
	PartTypes []string
	// NonTextExcerpt is a bounded excerpt of the first non-text part
	// that carried text ("" when no such part exists).
	NonTextExcerpt string
}

// ModelInfo is the catalog view of one model.
// ImageInput is only meaningful when ImageInputKnown is true — the
// catalog entry carried no capabilities signal when it is false, and
// callers must treat that as UNKNOWN, never as text-only (#1307
// fail-safe direction: a false "text-only" strips user images from
// vision-capable models).
//
// ImageInput OR-merges two signals: capabilities.input.image (opencode's
// models.dev catalog merge) and capabilities.attachment (the
// credential-declared capability — the only truthful signal for
// custom-endpoint models, where input.image is a synthesized false).
type ModelInfo struct {
	ContextLimit    int64
	ImageInput      bool
	ImageInputKnown bool
}

// AgentTurn is one completed workflow agent-node turn
// (SessionSendAgent's result): the harness-neutral view of the
// assistant exchange the executor surfaces as the node's output.
//
// Text is the "\n" join of the turn's TEXT parts (the executor's
// "response" field — empty text parts included, the opencode arm's
// parity rule). Tokens and Parts carry the opencode V1 response's
// info.tokens / parts verbatim (the executor envelope's "tokens" and
// "parts" fields — the engine injects tokens into {{.prevResult}});
// arms without those wire shapes leave them nil and the executor
// renders the fields absent. They are pass-through parity material,
// never re-derived.
type AgentTurn struct {
	MessageID string
	ModelID   string
	Text      string
	Tokens    *TurnTokens
	Parts     []TurnPart
}

// TurnTokens is the workflow envelope's token accounting — the
// opencode V1 info.tokens parity (input/output/total).
type TurnTokens struct {
	Input  int `json:"input"`
	Output int `json:"output"`
	Total  int `json:"total"`
}

// TurnPart is one response part in wire order — the opencode V1 parts
// parity (type/text).
type TurnPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
