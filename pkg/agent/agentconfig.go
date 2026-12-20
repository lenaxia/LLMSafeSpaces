// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package agent — AgentConfigWriter seam (US-65.1, design 0049 §5).
//
// This file defines the seam between platform code (cmd/workspace-agentd)
// and the agent-specific config writer. Platform code holds an
// AgentConfigWriter (interface) and calls Apply, branching on the
// returned restartRequired. The concrete implementation owns every
// detail of the underlying agent's config-merge semantics, file
// format, and restart policy.
//
// The opencode implementation lives in pkg/agent/opencode/. Platform
// code constructs the concrete type at boot (analogous to registering
// a database driver) and then treats it as the interface for every
// subsequent call.
//
// Design note — why partial-update input (Rule 12 override):
//
// design/0049 §5 specifies Apply(AgentConfigInput) and lists three
// sources (Providers, Model, Relay). A literal reading implies a
// full-replace input where the caller supplies all sources on every
// call. Code-study of the existing call sites
// (cmd/workspace-agentd/{secrets,relay_injector,pre_boot_relay}.go)
// shows that model is wrong: every existing caller updates ONE source
// per Apply call:
//
//   - the secrets apply pipeline: providers + MCP servers (model and relay
//     must survive from boot and injection respectively)
//   - relay_injector: relay only (providers came from init container's
//     FlushProviders, model came from workspace-config.json)
//   - pre_boot_relay: relay only (same source-of-truth split)
//
// Forcing each caller to read the writer's existing state to preserve
// sources it does not own would invert the writer's role as
// state-holder and re-introduce exactly the multiple-writer race
// fragility US-46.10 eliminated. The input is therefore a
// partial-update: pointer fields where nil = "leave this source
// unchanged".
//
// This file was deferred in worklog 0700 (Rule 12: speculative
// abstraction against a single consumer). User direction overrides
// that call: the seam is the foundation US-65.3 (opencode adapter)
// builds on, and shipping the adapter on top of an unsealed seam
// would propagate the leakage the design doc exists to fix.

package agent

import (
	"errors"
	"fmt"
	"strings"
)

// AgentConfigWriter is the seam between platform code and the
// agent-specific config writer. The interface is the ONLY surface
// platform code holds after construction; it does not import or
// reference the concrete type.
//
// Methods:
//
//   - Apply merges the supplied input onto the writer's existing
//     state and writes the result atomically. Returns
//     restartRequired=true when the running agent process must be
//     restarted to pick up the change (the opencode implementation
//     always returns true — opencode does not hot-reload its config
//     file). A future agent that hot-reloads returns false and the
//     platform's restart machinery no-ops.
//
//   - HasRelay reports whether the writer's current state includes a
//     relay block. Used by the readyz handler and the relay injector
//     short-circuit. Read-only — does not write.
//
// Thread-safety: implementations must be safe for concurrent use.
// The opencode implementation guards Apply with a mutex.
type AgentConfigWriter interface {
	Apply(in AgentConfigInput) (restartRequired bool, err error)
	HasRelay() bool
}

// ConfigLandedState reports the "write landed where this harness
// reads" invariant (#2164 scope 3, review Am. 3b): whether the
// writer's last render is present on disk at the location the
// harness actually reads its config from.
//
// The invariant exists because a multi-file writer (pi: models.json,
// auth.json, mcp.json, settings.json, APPEND_SYSTEM.md — each file
// individually atomic, no cross-file transaction) can be torn by a
// restart between per-file writes: some files from render N, some
// from render N-1. A torn config is detectable (Torn carries the
// file names whose bytes do not match the last render's manifest)
// and the next resync's Apply re-renders every file — the self-heal
// is observable as Landed flipping back to true.
type ConfigLandedState struct {
	// Landed is true when every file of the last completed render is
	// on disk byte-identical at the harness's read location.
	Landed bool
	// Location is the harness's config read coordinate (opencode:
	// the agent-config.json path; pi: the agent dir) — what the
	// report certifies.
	Location string
	// Torn lists the files whose on-disk bytes do not match the last
	// render manifest. Empty when Landed is true.
	Torn []string
	// Reason explains a not-landed state that is not a tear (no
	// manifest exists yet, the config file is absent, a manifest
	// read failed). Empty when Landed is true.
	Reason string
}

// ConfigLandedReporter is the OPTIONAL observability surface an
// AgentConfigWriter implementation exposes when its harness's config
// layout supports the landed-where-read check (#2164 scope 3,
// Am. 3b). Platform code (statusz) type-asserts the interface off the
// AgentConfigWriter it already holds — never constructing a concrete
// type for the check. Implementations must be read-only and safe for
// concurrent use.
type ConfigLandedReporter interface {
	ConfigLandedWhereRead() ConfigLandedState
}

// ModelSourceState reports the models seam's pod-side half (#2192,
// epic #2164 scope 2 / Am. 10): whether the platform's model source
// routed into the harness's model read — the chain the boot config
// stamp delivers (pi: the settings.json defaultProvider/defaultModel
// the writer resolves against its rendered provider set; opencode:
// the agent-config.json model). This is the state behind the
// `get_state model:unknown` incident class: opencode-shaped boot
// writes on a pi pod leave the model source absent or unresolvable,
// and the seam-routing block's models leg reads exactly that.
type ModelSourceState struct {
	// Routed is true when a model source is present AND resolves
	// against the harness's rendered provider set (pi) / is present in
	// the rendered config (opencode).
	Routed bool
	// Provider is the resolved provider ID (the "providerID" half of
	// the qualified form; "" when not routed).
	Provider string
	// Model is the resolved model ID ("" when not routed).
	Model string
	// Reason explains a not-routed state (no model source landed, or
	// the source does not resolve against the rendered providers).
	// Empty when Routed is true.
	Reason string
	// UnresolvedModel is the model source id when one is PRESENT but
	// does not resolve against the rendered provider set ("" when the
	// source routes, is absent, or the not-routed state has no id —
	// e.g. the boot chain's model leg never landed). The typed input
	// the spawn pre-flight gate (tsk-cloven-loggia-thirsts) reads so a
	// set-but-unresolvable source refuses spawns by data, never by
	// matching Reason prose.
	UnresolvedModel string
}

// UnresolvedModelError is the typed RENDER error both harness writers
// return when a model source claimed for the render does not resolve
// against the rendered provider catalog (tsk-cloven-loggia-thirsts,
// the 2026-12-13 incident: an unresolvable workspace model used to be
// silently omitted from the harness config, every spawned worker fell
// back to the harness default, and the degradation was invisible at
// every layer). The error names the unresolvable id AND the available
// provider/model set — the operator fixes the selection without a
// config archeology dig. Callers classify with errors.As.
type UnresolvedModelError struct {
	// Model is the unresolvable model source id ("providerID/modelID"
	// or the flat claim).
	Model string
	// Available is the rendered catalog at resolution failure — one
	// entry per rendered provider, sorted: "provider/model" for each
	// claimed model, "provider/*" for a provider whose model list is
	// undeclared (first-party — catalog-sourced, config-unverifiable).
	Available []string
}

func (e *UnresolvedModelError) Error() string {
	if len(e.Available) == 0 {
		return fmt.Sprintf("model %q does not resolve against the rendered provider catalog (no providers rendered — the selection cannot be served this render)", e.Model)
	}
	return fmt.Sprintf("model %q does not resolve against the rendered provider catalog (available: %s)",
		e.Model, strings.Join(e.Available, ", "))
}

// ModelSourceReporter is the OPTIONAL observability surface an
// AgentConfigWriter implementation exposes for the models seam's
// pod-side half (#2192 / epic #2164 Am. 10). Same discipline as
// ConfigLandedReporter: platform code (statusz's seam-routing block)
// type-asserts it off the AgentConfigWriter the process already
// holds — never constructing a concrete type for the check.
// Implementations must be read-only and safe for concurrent use.
type ModelSourceReporter interface {
	ModelSourceRouted() ModelSourceState
}

// --- cross-uid agent-config apply surface (2026-12-13 incident) ---------

// ConfigConflictReason is the closed reason set for a per-file
// agent-config conflict (ConfigFileConflict.Reason).
type ConfigConflictReason string

const (
	// ConfigConflictCrossUID is the incident's class: a file at one of
	// the harness's config paths is owned by another uid (a
	// workspace-user file in the shared sticky-bit agent dir) and
	// POSIX denies the writer unlink/rename over it — the entry cannot
	// land until the uid-1000 supervisor side quarantines the foreign
	// file (the escalation, ForeignEntryQuarantiner).
	ConfigConflictCrossUID ConfigConflictReason = "cross_uid_unreplaceable"
	// ConfigConflictWriteFailed is the non-ownership failure class on
	// one entry (EACCES/ENOSPC/EROFS on the write itself): isolated
	// and retried like the cross-uid class, never allowed to starve
	// the other entries.
	ConfigConflictWriteFailed ConfigConflictReason = "write_failed"
	// ConfigConflictForeignLink is the fs.protected_symlinks class
	// (the 0.44.47 models incident): a farm link at a harness path
	// points at our render target but is owned by another uid — in a
	// world-writable STICKY dir (the emptyDir default) the kernel
	// denies every other uid from following it, so the harness reads
	// nothing through it. Unresolvable in-process (the sticky dir also
	// forbids the unlink); the link's owning side must remove it.
	ConfigConflictForeignLink ConfigConflictReason = "foreign_link_unfollowable"
)

// ConfigFileConflict is one TYPED, SURFACED per-file conflict from the
// last config delivery pass (the farm ensure or an Apply). The
// 2026-12-13 orchestrator incident: a uid-1000 settings.json in the
// world-writable sticky /pi-agent dir made the uid-2000 writer's
// rename fail EPERM, one poisoned file failed the entire batch, and
// the App credential rotation starved for an hour behind it — with
// nothing but a raw EPERM string in the log. Every conflict is
// therefore recorded as this structured shape, surfaced on healthz
// (warning line + the configConflicts field) and mirrored by the
// controller into the Workspace's SecretsDelivery CRD surface.
// Silence on a conflict is the pre-fix behavior and is pinned red.
type ConfigFileConflict struct {
	// File is the managed file name ("settings.json", the arm's own
	// vocabulary for the entry).
	File string `json:"file"`
	// Path is the absolute path the conflict was detected at (the
	// harness's read coordinate — the original path of the foreign
	// file when a quarantine moved it).
	Path string `json:"path"`
	// Reason is the closed reason set above.
	Reason ConfigConflictReason `json:"reason"`
	// QuarantinedTo is where the foreign file was moved (the uid-1000
	// escalation's quarantine destination). Empty while the conflict
	// is unresolved; set when the escalation landed the quarantine —
	// the record then names where the user's file can be recovered
	// from, with Path naming the original location.
	QuarantinedTo string `json:"quarantinedTo,omitempty"`
	// Detail carries the underlying error string for diagnostics
	// (typed fields above are the machine surface; this is the log).
	Detail string `json:"detail,omitempty"`
}

// ErrConfigEntryConflict is the sentinel behind *ConfigApplyError:
// some per-file entries conflicted and did NOT land while every
// other entry landed. The batch caller treats it like the
// materializer's ErrPartialFailure — the partial state holds, the
// conflict is surfaced, and the level-triggered retry converges the
// conflicted entry (never a whole-batch rollback).
var ErrConfigEntryConflict = errors.New("agent-config entry conflict")

// ConfigApplyError is Apply's typed partial-failure return: the
// per-file conflicts of this pass. At least one entry landed — a
// whole-batch failure returns a plain error instead. errors.Is(err,
// ErrConfigEntryConflict) selects the partial-failure branch.
type ConfigApplyError struct {
	Conflicts []ConfigFileConflict
}

func (e *ConfigApplyError) Error() string {
	var b strings.Builder
	b.WriteString("agent-config apply: ")
	for i, c := range e.Conflicts {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s (%s", c.File, c.Reason)
		if c.QuarantinedTo != "" {
			b.WriteString(", quarantined to " + c.QuarantinedTo)
		}
		b.WriteString(")")
	}
	return b.String()
}

func (e *ConfigApplyError) Unwrap() error { return ErrConfigEntryConflict }

// ConfigConflictReporter is the OPTIONAL observability surface an
// AgentConfigWriter implementation exposes for its per-file apply
// conflicts: the current (unresolved-or-quarantined-this-pass)
// conflict set off the writer the process already holds — same
// type-assert discipline as ConfigLandedReporter. Platform code
// (healthz) renders the warning lines and the structured field the
// controller mirrors into SecretsDelivery. Implementations must be
// read-only and safe for concurrent use.
type ConfigConflictReporter interface {
	ConfigApplyConflicts() []ConfigFileConflict
}

// ForeignEntryQuarantiner is the cross-uid quarantine escalation
// seam: the callback an AgentConfigWriter (or its delivery store)
// calls when a foreign-owned file blocks one config entry. The
// implementer runs on the uid-1000 supervisor side — the one POSIX
// allows to unlink/rename workspace-user files in the shared sticky
// dir — and must move the foreign entry to a quarantine location,
// returning the destination (surfaced to the user with the original
// path). The two uids cooperate instead of deadlocking: the writer
// never gains foreign-file rights, the supervisor does the rename.
//
// agentd wires two implementations: the control-socket method
// (sidecar mode — the request crosses to the supervise-* process)
// and an in-process rename (single-container mode, where agentd
// itself IS the uid-1000 side). nil means no escalation is
// available (tests, or a writer constructed without one): the
// conflict is recorded, surfaced, and retried on the next pass —
// never silently swallowed, never allowed to block other entries.
type ForeignEntryQuarantiner func(path string) (quarantinedTo string, err error)

// ConfigDeliveryEnsurer is the OPTIONAL surface behind the
// symlink-delivery layer: the one-shot (idempotent, per-pass)
// establishment of the config-link farm — harness config paths in
// the user-writable dir become symlinks to the sidecar-owned render
// targets, and pre-existing real files at those paths are detected,
// quarantined (via the escalation when foreign), and replaced. The
// boot site calls it before the first Apply; the batch pipeline
// calls it before every Apply so a boot-time conflict (the
// supervisor side was not up yet) converges on the first resync.
// Returns the pass's conflict records for the log.
type ConfigDeliveryEnsurer interface {
	EnsureConfigDelivery() []ConfigFileConflict
}

// AgentConfigInput is the partial-update payload for Apply. Each
// pointer field is one source; nil means "leave the writer's existing
// state for this source unchanged". A non-nil pointer to a zero-value
// struct means "this source is now empty/disabled" — e.g.
// `Relay: &RelayState{}` clears the relay source.
//
// Fields are pointers (not values + a "set" bool) because:
//   - Pointer-omission composes cleanly with JSON encoding semantics
//     callers already understand.
//   - The zero value of the input struct is a valid no-op Apply.
type AgentConfigInput struct {
	// Providers updates the LLM provider set. The entries are
	// agent-neutral (ProviderEntry) — the writer for each harness
	// renders its own config format from them (#2193: no arm's
	// formatter output crosses the seam; the MCPServerEntry
	// precedent).
	//
	// A non-nil pointer with an empty Providers slice clears the
	// provider source.
	Providers *AgentProvidersChange

	// Model updates the default model selection. Empty string
	// (ModelSelection("")) clears the model source.
	Model *ModelSelection

	// Relay updates the relay state. A non-nil pointer with empty URL
	// clears the relay source (distinct from nil = leave unchanged).
	Relay *RelayState

	// MCPServers updates the MCP server list. A non-nil pointer with
	// an empty Servers slice clears the MCP source.
	MCPServers *MCPServerChange

	// AdminPrompt updates the platform-level system prompt rendered into
	// the agent's build prompt (replace semantics: the new Text fully
	// supersedes the prior source, side-car-loaded or rendered). A
	// non-nil pointer with empty Text clears the prompt source
	// (distinct from nil = leave unchanged).
	//
	// At bootstrap the writer loads this source from the side-car file
	// (WithAdminPromptPath — the materialize staging contract); this
	// field is the runtime update path so a caller can revise the
	// prompt without recreating the writer. It does NOT watch files.
	AdminPrompt *AdminPromptChange

	// AllowedDirs updates the glob patterns auto-approved as the
	// agent's external-directory allow rules. A non-nil pointer with an
	// empty Dirs slice clears the source. Same bootstrap/runtime split
	// as AdminPrompt: construction may load from the side-car file
	// (WithAllowedDirsPath); this field updates thereafter.
	AllowedDirs *AllowedDirsChange
}

// AdminPromptChange is the admin-prompt-source update payload. See
// AgentConfigInput.AdminPrompt for semantics.
type AdminPromptChange struct {
	Text string
}

// AllowedDirsChange is the allowed-dirs-source update payload. See
// AgentConfigInput.AllowedDirs for semantics.
type AllowedDirsChange struct {
	Dirs []string
}

// AgentProvidersChange is the provider-source update payload. See
// AgentConfigInput.Providers for semantics.
type AgentProvidersChange struct {
	// Providers is the full agent-neutral provider set (the
	// MCPServerChange.Servers precedent): each arm's writer renders
	// its own format from these entries. Empty slice = clear.
	Providers []ProviderEntry
}

// ProviderEntry is one LLM provider credential to render into the
// agent's config. Agent-neutral: the ID is the provider identity each
// harness keys its config by (opencode's provider-map key, pi's
// models.json providers key); which fields land in which file — and
// every format detail around them — is the arm's own render decision.
// A third harness implements the seam over these fields alone (#2193
// — the third-harness test: no sibling arm's wire format is parsed).
type ProviderEntry struct {
	// ID is the provider identity (the staged credential's slug).
	ID string
	// APIKey is the credential. BaseURL is the custom endpoint; empty
	// = first-party (the harness's catalog already defines it).
	APIKey  string
	BaseURL string
	// Models is the credential's model allowlist. Empty = no
	// per-model rendering.
	Models []ProviderModelEntry
	// Default is the fully-qualified default model
	// ("<providerID>/<modelID>") this credential declares, if any.
	// First-wins resolution (and whether it applies at all) is a
	// per-arm decision — opencode's boot formatter embeds it in the
	// config; the pi materialize chain re-applies it as the Model
	// source fallback.
	Default string
	// IsIRSABacked mirrors secrets.LLMProviderData.IsIRSABacked
	// (bedrock-irsa-design-sketch.md §2 "Adapter detection: new field,
	// not kind-sniffing"): an explicit, testable fact that this
	// credential's authentication is the pod's own AWS identity, not a
	// stored secret. APIKey is always empty when this is true — never
	// infer the fact from APIKey=="" alone, since a misconfigured or
	// legacy entry could share that shape by accident. Harness-neutral
	// by placement here: both opencode's and pi's writers read it to
	// decide whether to render credential fields at all.
	IsIRSABacked bool
	// Region is the AWS region an IRSA-backed credential's upstream is
	// scoped to (mirrors secrets.LLMProviderData.Region). Empty for
	// every other credential. Only meaningful when IsIRSABacked is
	// true; a future non-Bedrock IRSA-backed provider would read it
	// the same way.
	Region string
}

// ProviderModelEntry is one allowlisted model of a ProviderEntry.
// Agent-neutral; per-arm rendering decides the wire shape (opencode's
// models object, pi's models array).
type ProviderModelEntry struct {
	ID   string
	Name string
	// ContextLimit / OutputLimit are the declared context/output
	// token caps — independent declarations: either may carry a value
	// while the other is zero. Arms that require pair completeness
	// (opencode's schema: required ["context","output"]) omit the
	// whole limit block when either is zero; arms with per-field
	// slots (pi's contextWindow/maxTokens) render exactly the
	// declared fields.
	ContextLimit int
	OutputLimit  int
	// Attachment is the credential owner's declaration that the model
	// accepts image input. Tri-state: nil = undeclared (the harness's
	// own catalog decides), true/false = declared truth.
	Attachment *bool
}

// ModelSelection is the fully-qualified "providerID/modelID" string
// the agent expects in its config. Platform code resolves the
// providerID before calling Apply; the writer does not look it up.
//
// Empty string = clear the model source.
type ModelSelection string

// RelayModel is one free-tier model discovered by the relay
// injector. Mirrors opencode.RelayModel (and the controller's
// freemodels.Model wire format) — the type is agent-neutral at this
// layer; the opencode adapter converts.
type RelayModel struct {
	ID           string
	Name         string
	ContextLimit int
	OutputLimit  int
}

// RelayState describes what the relay injector discovered. A
// pointer-to-zero-value means "relay disabled" (empty URL); nil means
// "leave the existing relay source unchanged". The two are distinct
// and load-bearing — see AgentConfigInput.Relay.
type RelayState struct {
	URL    string
	Models []RelayModel
}

// MCPServerEntry is one MCP server to render into the agent's config.
// Agent-neutral: the opencode adapter converts to opencode's
// remote/local shape via pkg/agentd/secrets.RenderOpencodeMCPServerEntry.
type MCPServerEntry struct {
	Name      string
	Transport string // http, sse, or stdio
	URL       string
	Command   string
	Args      []string
	TimeoutMs int
	Env       map[string]string
	Headers   map[string]string
}

// MCPServerChange is the MCP-source update payload. See
// AgentConfigInput.MCPServers for semantics.
type MCPServerChange struct {
	Servers []MCPServerEntry
}
