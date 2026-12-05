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
	Slug  string `json:"slug"`
	Model *struct {
		ID         string `json:"id"`
		ProviderID string `json:"providerID"`
	} `json:"model"`
	Time struct {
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
