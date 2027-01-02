// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package opencode owns the opencode agent runtime integration. This file
// implements the SINGLE writer of opencode's agent-config.json.
//
// Containment (Epic 65 / Rule 12): every byte of opencode config-shape
// knowledge — the $schema URL, the "provider" map, the "opencode-relay"
// relay block, "disabled_providers", the "agent.build.prompt" deep-merge,
// the top-level "permission.external_directory" merge (the LIVE key on
// pinned opencode 1.18.15 — mode.permissions is inert, corpse #5), the
// "mcp" section — lives here, behind the pkg/agent/opencode/ seam. Platform code
// (cmd/workspace-agentd) constructs a ConfigWriter via NewConfigWriter
// and calls the exported setters; it does not know what the rendered
// JSON looks like.
//
// Before US-46.10, four independent code paths wrote agent-config.json
// with no coordination. AgentConfigWriter (now ConfigWriter) eliminated
// that fragility by being the sole writer: it holds independent sources
// and Rebuild merges them into a complete config written atomically via
// temp-file + os.Rename. This file was relocated from
// cmd/workspace-agentd/agent_config_writer.go (package main) to here so
// the opencode config knowledge is importable, independently testable,
// and behind the existing boundary. LLMSafeSpaces#486's schema-validation
// harness travels with it (configwriter_schema_test.go).

package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
	dsecrets "github.com/lenaxia/llmsafespaces/pkg/agentd/secrets"
	"github.com/lenaxia/llmsafespaces/pkg/types"
)

// RelayModel is one free-tier model discovered from opencode's /provider
// endpoint by the relay injector. The writer renders it into the
// opencode-relay provider block's "models" map.
type RelayModel struct {
	ID           string
	Name         string
	ContextLimit int
	OutputLimit  int
}

// MCPServerEntry is one staged MCP server, carrying the fields needed to
// render its opencode config entry (local or remote shape per the contract).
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

// agentConfigFileBase is the opencode config file's base name — the
// ONE managed entry of this writer's delivery store (the farm's link
// name; the receipt key the conflict ledger records).
const agentConfigFileBase = "agent-config.json"

// WithConfigStore arms the cross-uid delivery discipline
// (configdelivery.Store): with a target dir, the write lands on the
// sidecar-owned target and the harness path (w.path, where OPENCODE
// CONFIG points) becomes a link the ensure pass establishes — never
// a write coordinate in a dir the harness user can write; flat
// otherwise (per-entry fail-soft + the quarantine escalation on
// today's coordinate). The seam (Apply's contract) is unchanged;
// only the write coordinate moves.
func WithConfigStore(store *configdelivery.Store) ConfigWriterOption {
	return func(w *ConfigWriter) { w.store = store }
}

// ConfigApplyConflicts implements agent.ConfigConflictReporter: the
// store's current typed conflict ledger (ensure-pass records plus
// the last write's record). healthz renders it; the controller
// mirrors it into the Workspace's SecretsDelivery surface. Silence
// on a live conflict is the pre-fix behavior and is pinned red.
func (w *ConfigWriter) ConfigApplyConflicts() []agent.ConfigFileConflict {
	return w.store.Conflicts()
}

// EnsureConfigDelivery implements agent.ConfigDeliveryEnsurer: the
// idempotent link-farm pass for the one managed entry (a pre-existing
// real file at the harness path — boot-migration residue or a hostile
// file — is quarantined, escalating cross-uid, and replaced by the
// link). Boot calls it once; the batch pipeline calls it before every
// Apply. Flat mode is a no-op.
func (w *ConfigWriter) EnsureConfigDelivery() []agent.ConfigFileConflict {
	return w.store.Ensure()
}

// relaySource holds the relay URL and free model list that the relay
// injector discovered from opencode's /provider endpoint.
type relaySource struct {
	url    string
	models []RelayModel
}

// ConfigWriterOption configures a ConfigWriter at construction.
type ConfigWriterOption func(*ConfigWriter)

// WithAdminPromptPath sets the path to the admin-configured system prompt
// file (written by the agentd bootstrap subcommand). The writer reads it
// once at construction. Empty (the default) means no admin-prompt source.
func WithAdminPromptPath(p string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.adminPromptPath = p }
}

// WithAllowedDirsPath sets the path to the instance's
// allowedExternalDirectories JSON array (written by the bootstrap
// subcommand). The writer reads it once at construction. Empty (the
// default) means no external-directory allow-rules are injected.
func WithAllowedDirsPath(p string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.allowedDirsPath = p }
}

// WithAgentRolesPath sets the path to the workspace's addressable
// agent-role vocabulary (a types.MaterializedAgentRole JSON array
// written by the agentd bootstrap subcommand). The writer reads it
// once at construction and materializes each role as a NAMED opencode
// agent (agent.<roleID> — the A8 resolution seam for board
// stage-persona dispatches). Empty (the default) means no role
// materialization.
func WithAgentRolesPath(p string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.agentRolesPath = p }
}

// WithPreMarshalHook registers a function invoked on the rendered config
// map immediately before final marshal. agentd uses this to inject its
// built-in admin MCP server (the "llmsafespaces" entry pointing at
// agentd's own admin port) without this package needing to know that
// port. nil (the default) means no hook.
func WithPreMarshalHook(fn func(map[string]json.RawMessage)) ConfigWriterOption {
	return func(w *ConfigWriter) { w.preMarshalHook = fn }
}

// ConfigWriter is the single writer of agent-config.json within the
// agentd process. All config changes (provider credentials, model
// selection, relay injection, MCP servers) go through SetProviders /
// SetModel / SetRelay / SetMCPServers followed by Rebuild.
//
// Thread-safe: all mutating methods acquire mu. Rebuild serializes the
// read-merge-write cycle so concurrent reloads and relay injection
// cannot interleave.
type ConfigWriter struct {
	mu   sync.Mutex
	path string
	// store is the cross-uid delivery discipline the config write
	// routes through (configdelivery.Store; the 2026-12-13 incident
	// fix). Armed with a target dir it is the symlink-delivery farm
	// (the write lands on the sidecar-owned TARGET; the harness path
	// becomes a link — never a write coordinate in the user-writable
	// dir); flat otherwise (today's coordinate + per-entry fail-soft
	// + the quarantine escalation). Never nil after construction.
	store           *configdelivery.Store
	providerRaw     json.RawMessage               // compact "provider" map JSON rendered from agent.ProviderEntry (setProvidersLocked); nil = no providers
	model           string                        // fully-qualified "providerID/modelID" form; "" = no model
	relay           *relaySource                  // nil = relay not yet injected / skipped
	mcpServers      []MCPServerEntry              // staged MCP servers from SetMCPServers; nil = none
	adminPrompt     string                        // admin-configured system prompt; "" = none
	agentRoles      []types.MaterializedAgentRole // roles materialized as named agents; nil = none
	agentRaw        json.RawMessage               // existing "agent" config from loadExisting, preserved across rebuilds
	modeRaw         json.RawMessage               // existing "mode" config from loadExisting, preserved across rebuilds
	permissionRaw   json.RawMessage               // existing top-level "permission" config from loadExisting; the LIVE permission key on pinned opencode (tier-ruling wire finding: mode.permissions is inert)
	mcpRaw          json.RawMessage               // existing "mcp" object from loadExisting (e.g. user-staged servers written by materialize, Epic 53); re-emitted when no staged source. Non-object or null sections are NOT captured (dropped, not round-tripped)
	pluginRaw       json.RawMessage               // existing "plugin" string-array from loadExisting (user-staged plugins); re-emitted verbatim. Non-array shapes are NOT captured
	allowedDirs     []string                      // glob patterns, merged as external_directory allow-rules
	injectedDirs    []string                      // external_directory keys the writer last injected (or recovered from a prior render); stripped from modeRaw when the AllowedDirs source changes so replace/clear are authoritative over prior renders
	adminPromptPath string                        // path to admin-prompt file; "" = skip
	allowedDirsPath string                        // path to allowed-dirs JSON; "" = skip
	agentRolesPath  string                        // path to agent-roles JSON; "" = skip
	preMarshalHook  func(map[string]json.RawMessage)
	deadlines       *ProviderDeadlines // #2585: rendered into every provider block; nil = options untouched (providerdeadlines.go)
}

// NewConfigWriter creates the writer and initializes its sources from
// the existing agent-config.json file (written by the materialize
// subcommand at boot), the admin-prompt file, and the allowed-dirs file.
// Options set the paths; absent options mean the corresponding source is
// skipped. If agent-config.json is absent or corrupt, sources start
// empty and the first Rebuild creates a fresh file.
func NewConfigWriter(path string, opts ...ConfigWriterOption) *ConfigWriter {
	w := &ConfigWriter{path: path}
	for _, opt := range opts {
		opt(w)
	}
	if w.store == nil {
		// Default: the flat discipline over the config file's own
		// directory — today's write coordinate, plus per-entry fail-soft
		// and the typed conflict surface (sidecar mode arms
		// WithConfigStore with the farm + the control-socket escalator;
		// the production opencode topology keeps the flat coordinate
		// because /agentd-config is sidecar-RW / workspace-RO — the
		// same integrity by mount the farm gives a shared dir).
		w.store = configdelivery.NewStore(filepath.Dir(path), "", nil)
	}
	w.store.Manage(agentConfigFileBase)
	w.loadExisting()
	w.loadAdminPrompt()
	w.loadAllowedDirs()
	w.loadAgentRoles()
	return w
}

// loadExisting reads the current agent-config.json and captures the
// provider map and model as sources. Called once at construction.
// Silent on error — a missing or corrupt file means the writer starts
// empty, which is correct for zero-credential users.
func (w *ConfigWriter) loadExisting() {
	data, err := os.ReadFile(w.path)
	if err != nil || len(data) == 0 {
		return
	}
	var cfg struct {
		Provider   json.RawMessage `json:"provider"`
		Model      string          `json:"model,omitempty"`
		Agent      json.RawMessage `json:"agent,omitempty"`
		Mode       json.RawMessage `json:"mode,omitempty"`
		MCP        json.RawMessage `json:"mcp,omitempty"`
		Plugin     json.RawMessage `json:"plugin,omitempty"`
		Permission json.RawMessage `json:"permission,omitempty"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return
	}
	w.providerRaw = cfg.Provider
	w.model = cfg.Model
	w.agentRaw = cfg.Agent
	w.modeRaw = cfg.Mode
	w.permissionRaw = cfg.Permission

	// Preserve the on-disk "mcp" section (user-staged servers written by
	// the materialize subcommand, Epic 53). Without this, any rebuild
	// from a writer whose staged MCP source is nil (boot normalize,
	// pre-boot relay, relay injector) would silently delete the user's
	// servers: rebuildLocked emitted "mcp" only from staged state.
	// Staged sources (SetMCPServers / Apply MCPServers) remain
	// authoritative and supersede the captured section entirely.
	// Only a JSON object is captured — null / arrays / scalars are
	// dropped rather than round-tripped into the output.
	if len(cfg.MCP) > 0 {
		var mcpMap map[string]json.RawMessage
		if json.Unmarshal(cfg.MCP, &mcpMap) == nil && mcpMap != nil {
			w.mcpRaw = cfg.MCP
		}
	}

	// Preserve the on-disk "plugin" section (user-staged plugins) the
	// same way as "mcp": without capture, any rebuild would silently
	// delete the user's plugins. Only a JSON array of strings is
	// captured — other shapes are dropped, never round-tripped into
	// the output.
	if len(cfg.Plugin) > 0 {
		var plugins []string
		if json.Unmarshal(cfg.Plugin, &plugins) == nil && plugins != nil {
			w.pluginRaw = cfg.Plugin
		}
	}

	// Recover the writer-injected external_directory keys from a
	// previously rendered mode block (the post-boot-normalize pod
	// state). Fail-closed heuristic: every map-form entry valued
	// "allow" is treated as writer-injected — a user-authored allow is
	// indistinguishable from a writer-rendered one in the artifact, so
	// a later AllowedDirs replace/clear sweeps it too. Deny/ask rules
	// and bare-string policies are distinguishable and survive. The
	// ambiguity dissolves in increment 3 (#860, pure render: injected
	// keys tracked in writer state, not re-derived from the artifact).
	if len(cfg.Mode) > 0 {
		var mode struct {
			Permissions struct {
				ExternalDirectory map[string]string `json:"external_directory"`
			} `json:"permissions"`
		}
		if json.Unmarshal(cfg.Mode, &mode) == nil {
			for k, v := range mode.Permissions.ExternalDirectory {
				if v == "allow" {
					w.injectedDirs = append(w.injectedDirs, k)
				}
			}
		}
	}

	// tier ruling: recover from the LIVE top-level permission key too — the
	// same fail-closed allow-valued heuristic, and TIER "allow" keys are
	// excluded (the floor re-applies those itself; treating them as
	// injected would let an AllowedDirs clear drop pre-allow tier rules
	// from prior renders — the floor re-stamps them in the same rebuild,
	// so the exclusion is hygiene, not correctness).
	if len(cfg.Permission) > 0 {
		var perm struct {
			ExternalDirectory map[string]string `json:"external_directory"`
		}
		if json.Unmarshal(cfg.Permission, &perm) == nil {
			for k, v := range perm.ExternalDirectory {
				if v == "allow" {
					if _, tier := platformPermissionTiers[k]; tier {
						continue
					}
					w.injectedDirs = append(w.injectedDirs, k)
				}
			}
		}
	}

	// 2026-06-23 cold-start optimization (item #1a, Phase D): detect
	// a pre-boot-injected relay block and set the writer's relay
	// source so hasRelay() returns true. Without this, the legacy
	// in-pod startRelayInjector goroutine would think no relay is
	// configured (writer.relay == nil) and run its full
	// fetch+kill+restart cycle redundantly, defeating the entire
	// point of Phase C.
	//
	// We extract just enough info to satisfy HasRelay() — the actual
	// relay config is already on disk, so we don't need to round-trip
	// the full URL or model list back into the writer's source. A
	// sentinel non-nil relaySource is sufficient, but we populate
	// fields where we can so any future caller that introspects the
	// writer sees consistent state.
	if len(cfg.Provider) > 0 {
		var providers map[string]json.RawMessage
		if err := json.Unmarshal(cfg.Provider, &providers); err == nil {
			if relayRaw, ok := providers["opencode-relay"]; ok {
				w.relay = parseRelayFromExisting(relayRaw)
			}
		}
	}
}

// loadAdminPrompt reads the admin-configured system prompt file (path
// set via WithAdminPromptPath). Loaded once at init; persists across all
// rebuilds. Changes take effect on next pod boot (design decision: no
// hot-reload).
func (w *ConfigWriter) loadAdminPrompt() {
	if w.adminPromptPath == "" {
		return
	}
	data, err := os.ReadFile(w.adminPromptPath)
	if err != nil || len(data) == 0 {
		return
	}
	w.adminPrompt = string(data)
}

// loadAgentRoles reads the workspace's addressable agent-role
// vocabulary (written by the bootstrap subcommand as a JSON array of
// types.MaterializedAgentRole). Loaded once at init; persists across
// all rebuilds — role changes take effect on the next pod boot (the
// same freshness contract as the admin prompt). Silent on error: a
// missing or corrupt file means no named agents are materialized, and
// a stage-persona dispatch for a role then fails the A8 pre-validation
// loudly (agent_not_found) instead of silently running the build
// agent. Entries with a blank ID are skipped (the ID is the opencode
// agent name — the dispatch key).
func (w *ConfigWriter) loadAgentRoles() {
	if w.agentRolesPath == "" {
		return
	}
	data, err := os.ReadFile(w.agentRolesPath)
	if err != nil || len(data) == 0 {
		return
	}
	var roles []types.MaterializedAgentRole
	if json.Unmarshal(data, &roles) != nil {
		return
	}
	w.agentRoles = sanitizeAgentRoles(roles)
}

// sanitizeAgentRoles drops entries that cannot name an opencode agent
// (blank/whitespace ID) and de-duplicates by ID (first entry wins —
// platform scope is delivered before org scope by the bootstrap).
func sanitizeAgentRoles(roles []types.MaterializedAgentRole) []types.MaterializedAgentRole {
	out := make([]types.MaterializedAgentRole, 0, len(roles))
	seen := make(map[string]struct{}, len(roles))
	for _, r := range roles {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		r.ID = id
		out = append(out, r)
	}
	return out
}

// setAllowedDirsPath overrides the allowed-dirs file path. Test seam so
// tests can point at a t.TempDir() file instead of a production path.
// The constructor already called loadAllowedDirs() with the option path
// (or no path); calling this after construction + calling loadAllowedDirs()
// again re-reads from the new path.
func (w *ConfigWriter) setAllowedDirsPath(p string) {
	w.allowedDirsPath = p
}

// loadAllowedDirs reads the instance's allowedExternalDirectories setting
// (written by the bootstrap subcommand as a JSON array of glob patterns)
// and stores the patterns as the external_directory allow-rule source.
// Silent on error — a missing or corrupt file means no allow-rules are
// injected, which is correct (agents prompt as before). Patterns are
// de-duplicated to keep the rendered config clean.
func (w *ConfigWriter) loadAllowedDirs() {
	if w.allowedDirsPath == "" {
		return
	}
	w.allowedDirs = nil
	data, err := os.ReadFile(w.allowedDirsPath)
	if err != nil || len(data) == 0 {
		return
	}
	var patterns []string
	if json.Unmarshal(data, &patterns) != nil {
		return
	}
	w.allowedDirs = sanitizeAllowedDirs(patterns)
	// The side-car patterns are what this writer will inject; UNION them
	// with the injected-dirs set recovered from a previously rendered
	// mode block (loadExisting ran first) — a restart must retain
	// authority over entries a prior writer lifetime rendered (e.g. a
	// runtime AllowedDirs Apply before the restart), or a later clear
	// would resurrect them (round-2 review: the side-car load used to
	// overwrite the recovered set wholesale).
	seen := make(map[string]struct{}, len(w.injectedDirs)+len(w.allowedDirs))
	union := make([]string, 0, len(w.injectedDirs)+len(w.allowedDirs))
	for _, set := range [][]string{w.injectedDirs, w.allowedDirs} {
		for _, p := range set {
			if _, dup := seen[p]; dup {
				continue
			}
			seen[p] = struct{}{}
			union = append(union, p)
		}
	}
	w.injectedDirs = union
}

// parseRelayFromExisting extracts URL + models from a pre-injected
// opencode-relay provider block. Used by loadExisting to make the
// writer aware of a relay block written by the materialize subcommand
// (Phase C) before agentd started.
//
// Returns a populated *relaySource on success, or a sentinel
// non-nil source with empty fields if extraction fails — the
// non-nil-ness is what matters for HasRelay().
func parseRelayFromExisting(relayRaw json.RawMessage) *relaySource {
	var entry struct {
		Options struct {
			BaseURL string `json:"baseURL"`
		} `json:"options"`
		Models map[string]struct {
			Name  string `json:"name"`
			Limit struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
		} `json:"models"`
	}
	src := &relaySource{}
	if err := json.Unmarshal(relayRaw, &entry); err != nil {
		// Block exists but isn't parseable — still set non-nil
		// sentinel so HasRelay() reports true. Rebuild() will
		// regenerate the block from defaults if anyone calls it.
		return src
	}
	src.url = entry.Options.BaseURL
	for id, m := range entry.Models {
		src.models = append(src.models, RelayModel{
			ID:           id,
			Name:         m.Name,
			ContextLimit: m.Limit.Context,
			OutputLimit:  m.Limit.Output,
		})
	}
	return src
}

// SetProviders updates the provider source from agent-neutral
// ProviderEntry values — the seam's carrier since #2193 (the
// Formatted-bytes passthrough is gone; this writer renders its own
// format from the entries). The Model source is NOT captured from the
// entries' Default fields — model selection is owned by SetModel (set
// at boot via loadExisting) and must survive credential reloads.
func (w *ConfigWriter) SetProviders(entries []agent.ProviderEntry) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.setProvidersLocked(entries)
}

// SetModel updates the model source. Called by applyWorkspaceConfig
// at boot (via the materialize subcommand) to set the default model
// from workspace-config.json.
//
// No-silent-fallback contract (tsk-cloven-loggia-thirsts): a model
// source set here (or via Apply's Model field, or inherited from disk)
// must RESOLVE against the provider map the render emits — a
// set-but-unresolvable source is a RENDER ERROR
// (agent.UnresolvedModelError, naming the id and the available
// catalog) at every rebuild, never a verbatim poison re-render.
func (w *ConfigWriter) SetModel(model string) {
	w.mu.Lock()
	w.model = model
	w.mu.Unlock()
}

// SetRelay updates the relay source after the relay injector successfully
// discovers the free model list. The writer stores the URL and models;
// Rebuild merges them into the provider map.
func (w *ConfigWriter) SetRelay(url string, models []RelayModel) {
	w.mu.Lock()
	w.relay = &relaySource{url: url, models: models}
	w.mu.Unlock()
}

// SetMCPServers replaces the MCP server source. Called after materialize
// stages MCP server entries from secrets.json. Each server renders as one
// entry in the opencode "mcp" top-level config section.
func (w *ConfigWriter) SetMCPServers(servers []MCPServerEntry) {
	w.mu.Lock()
	w.mcpServers = servers
	w.mu.Unlock()
}

// HasRelay returns true if the relay injector has successfully injected
// relay config. Used by the readyz handler for the RelayInjected signal.
func (w *ConfigWriter) HasRelay() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.relay != nil
}

// ConfigLandedWhereRead implements agent.ConfigLandedReporter (#2164
// scope 3, Am. 3b): the opencode config surface is ONE file, written
// by a single atomic rename — there is no torn-revision class to
// detect, so the invariant reduces to "the file exists at the path
// opencode reads and parses as the JSON object the writer emits".
// Read-only.
func (w *ConfigWriter) ConfigLandedWhereRead() agent.ConfigLandedState {
	state := agent.ConfigLandedState{Location: w.path}
	data, err := os.ReadFile(w.path)
	if err != nil {
		state.Reason = "agent-config.json absent at the opencode read location"
		return state
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) != nil {
		state.Reason = "agent-config.json unparseable at the opencode read location"
		return state
	}
	state.Landed = true
	return state
}

// Compile-time optional-observability assertions (#2192 Am. 10): the
// writer exposes the models leg's surface; drift breaks HERE.
var _ agent.ModelSourceReporter = (*ConfigWriter)(nil)

// ModelSourceRouted is the models seam's pod-side observability
// surface (#2192, epic #2164 Am. 10 — the statusz seam-routing block's
// models:routed leg): whether the platform's model source ROUTED into
// the harness's model read — the fully-qualified "providerID/modelID"
// the render emits as agent-config.json's model key (opencode reads
// its default model there), RESOLVED against the rendered provider set
// the way the render itself verifies it (tsk-cloven-loggia-thirsts:
// the leg is honest over poisoned disk state — a source no rendered
// provider serves reports unrouted with the id named, the surface the
// board spawner's spawn pre-flight gate reads). Read-only,
// mutex-guarded (SetModel writes the source under the same lock);
// never an I/O probe.
func (w *ConfigWriter) ModelSourceRouted() agent.ModelSourceState {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.model == "" {
		return agent.ModelSourceState{
			Reason: "no model source (the boot chain's model leg never landed — agent-config.json carries no model key)",
		}
	}
	providers := w.renderedProviderMapLocked()
	provider, modelID, ok := w.resolveModelLocked(providers)
	if !ok {
		return agent.ModelSourceState{
			Reason:          fmt.Sprintf("model source %q does not resolve against the rendered provider set", w.model),
			UnresolvedModel: w.model,
		}
	}
	return agent.ModelSourceState{
		Routed:   true,
		Provider: provider,
		Model:    modelID,
	}
}

// renderedProviderMapLocked is the provider map the render emits:
// the provider source plus the relay entry (when set) — the same view
// rebuildLocked verifies the model source against.
func (w *ConfigWriter) renderedProviderMapLocked() map[string]json.RawMessage {
	providers := make(map[string]json.RawMessage)
	if len(w.providerRaw) > 0 {
		_ = json.Unmarshal(w.providerRaw, &providers)
	}
	if providers == nil {
		providers = map[string]json.RawMessage{}
	}
	dropDeadlineOnlyBlocks(providers) // the render's resolveView (rebuildLocked)
	if w.relay != nil {
		if entry, err := buildRelayProviderEntry(w.relay.url, w.relay.models); err == nil {
			providers["opencode-relay"] = entry
		}
	}
	return providers
}

// Rebuild merges all sources (providers, model, relay, MCP, admin prompt,
// allowed dirs) and writes the complete agent-config.json atomically via
// temp-file + os.Rename.
//
// Merge semantics:
//   - $schema is always set to "https://opencode.ai/config.json"
//   - provider map = existing providers (from SetProviders or loadExisting)
//   - opencode-relay (if relay is set). No existing provider is removed.
//   - model = the model source (from SetModel or loadExisting) —
//     verified against the rendered provider map (relay entry
//     included): a set-but-unresolvable source is a RENDER ERROR
//     (agent.UnresolvedModelError naming the id and the available
//     catalog — tsk-cloven-loggia-thirsts), never a verbatim poison
//     re-render. The boot materialize arm owns the omit + marker
//     surface for a workspace default that cannot resolve; the writer
//     refuses to carry an unverifiable selection into the file.
//   - disabled_providers = ["opencode"] (only if relay is set)
//   - agent.build.prompt = admin prompt (deep-merged into existing build agent)
//   - permission.external_directory = allowed-dirs glob allow-rules + the
//     platform tier floor (top-level — the LIVE key; mode.permissions is inert)
//   - mcp = staged MCP servers + pre-marshal hook additions
//
// The temp-file + rename pattern ensures readers never see a partially
// written file. os.Rename is atomic on POSIX filesystems (same mount).
//
// Thread-safety: Rebuild acquires w.mu for the whole read-merge-write
// cycle so concurrent Rebuild/SetX calls cannot interleave.
func (w *ConfigWriter) Rebuild() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rebuildLocked()
}

// rebuildLocked is Rebuild without the lock acquire. Caller must hold w.mu.
// Used by Apply to merge multiple source updates into a single atomic
// read-merge-write cycle (Rule 11 F1: Apply atomicity contract).
func (w *ConfigWriter) rebuildLocked() error {

	cfg := make(map[string]json.RawMessage)

	schema, _ := json.Marshal("https://opencode.ai/config.json")
	cfg["$schema"] = schema

	// Build provider map from the provider source.
	providers := make(map[string]json.RawMessage)
	if len(w.providerRaw) > 0 {
		if err := json.Unmarshal(w.providerRaw, &providers); err != nil {
			return fmt.Errorf("agent-config writer: parse provider source: %w", err)
		}
		// JSON null nils even a pre-initialized map — re-arm before the
		// relay merge writes into it (nil-map panic guard, round-4 review).
		if providers == nil {
			providers = map[string]json.RawMessage{}
		}
	}
	// #2631 r1: a deadline-only block is the writer's own render for the
	// auth-store class (below). Drop a carried-over one so every render
	// re-decides it from this render's inputs (a relay or a real opencode
	// block supersedes it) and the model resolution never sees it.
	dropDeadlineOnlyBlocks(providers)

	// Merge relay provider if relay is set.
	if w.relay != nil {
		relayEntry, err := buildRelayProviderEntry(w.relay.url, w.relay.models)
		if err != nil {
			return fmt.Errorf("agent-config writer: build relay provider: %w", err)
		}
		providers["opencode-relay"] = relayEntry

		disabled, _ := json.Marshal([]string{"opencode"})
		cfg["disabled_providers"] = disabled
	}

	// resolveView is the provider map as the inputs define it: the model
	// resolution below never counts the deadline-only block (it carries
	// no catalog and no credential; resolving against it would change
	// which selections the no-silent-fallback contract accepts).
	resolveView := providers

	// #2585: the provider deadlines ride every block this render emits
	// (credential, relay, and blocks carried over from the boot
	// materialize). #2631 r1: the auth-store-delivered class (the zen
	// credential, AuthStoreDelivered) renders no block of its own, so the
	// writer adds a deadline-only "opencode" block for it; opencode merges
	// it with the auth-store credential and the built-in catalog (proven on
	// the pinned 2.5.1, provider_deadline_authstore_integration_test.go).
	// Not under a relay: the relay disables the built-in opencode provider.
	if w.deadlines != nil {
		providers = withAuthStoreDeadlineBlock(providers, w.relay == nil)
		if err := applyProviderDeadlines(providers, *w.deadlines); err != nil {
			return fmt.Errorf("agent-config writer: provider deadlines: %w", err)
		}
	}

	if len(providers) > 0 {
		providerJSON, err := json.Marshal(providers)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal provider map: %w", err)
		}
		cfg["provider"] = providerJSON
	}

	if w.model != "" {
		// No-silent-fallback contract (tsk-cloven-loggia-thirsts): the
		// model source must resolve against the provider map THIS render
		// emits (relay entry included — the merge above precedes the
		// check). A set-but-unresolvable source never re-renders
		// verbatim: pre-fix it poisoned opencode's model resolution
		// (ProviderModelNotFoundError on every prompt of every session —
		// the born-broken pod); post-fix the render fails with the typed
		// error naming the id and the available catalog, the Apply rolls
		// back, and the on-disk config keeps its last-good bytes. The
		// resync path surfaces the failure as its 500 (never a wedge —
		// the boot materialize writes the config directly and owns the
		// omit+marker surface for a workspace default that cannot
		// resolve). Semantics are the boot resolver's verbatim
		// (resolveModelWithProvider, cmd/workspace-agentd/secrets.go).
		if _, _, ok := w.resolveModelLocked(resolveView); !ok {
			return &agent.UnresolvedModelError{
				Model:     w.model,
				Available: availableCatalog(resolveView),
			}
		}
		modelJSON, _ := json.Marshal(w.model)
		cfg["model"] = modelJSON
	}

	// Merge admin prompt into opencode's `agent` config block. Sets
	// agent.build.prompt so opencode injects it as the build agent's
	// system prompt (see AgentConfig at https://opencode.ai/config.json).
	// Existing agent config from loadExisting is preserved; the admin
	// prompt overrides only agent.build.prompt.
	//
	// LLMSafeSpaces#486: this block previously emitted `agents.build.system`,
	// which does not exist in opencode's config schema — the top-level key
	// is `agent` (singular) and the AgentConfig field is `prompt`, not
	// `system`. Every non-empty adminPrompt made opencode reject the
	// config with ConfigInvalidError → all session endpoints 500'd.
	if w.adminPrompt != "" || len(w.agentRaw) > 0 || len(w.agentRoles) > 0 {
		agent := make(map[string]json.RawMessage)
		if len(w.agentRaw) > 0 {
			_ = json.Unmarshal(w.agentRaw, &agent)
			// JSON null nils even a pre-initialized map — re-arm before
			// the prompt merge writes into it (nil-map panic guard).
			if agent == nil {
				agent = map[string]json.RawMessage{}
			}
		}
		if w.adminPrompt != "" {
			// Deep-merge into any existing build agent config so we only
			// override "prompt" and preserve sibling fields (tools, model,
			// mode, temperature, etc.) rather than wholesale-replacing.
			var existingBuild map[string]json.RawMessage
			if raw, ok := agent["build"]; ok {
				_ = json.Unmarshal(raw, &existingBuild)
			}
			if existingBuild == nil {
				existingBuild = map[string]json.RawMessage{}
			}
			promptJSON, _ := json.Marshal(w.adminPrompt)
			existingBuild["prompt"] = promptJSON
			buildJSON, err := json.Marshal(existingBuild)
			if err != nil {
				return fmt.Errorf("agent-config writer: marshal build agent: %w", err)
			}
			agent["build"] = buildJSON
		}
		// Materialize the agent-role vocabulary as NAMED opencode agents
		// (agent.<roleID>): the board stage-persona dispatch carries the
		// role ID as the opencode agentID (NODE-EXECUTE-CONTRACT §A8),
		// and opencode resolves agentID against exactly this map — an
		// absent name silently falls back to the build agent, so the
		// role MUST be materialized here for its system prompt (and
		// model/mode/tools) to reach the spawned worker. Role-provided
		// fields override (the role IS the definition), any sibling
		// fields of a pre-existing entry are preserved.
		for _, role := range w.agentRoles {
			var existing map[string]json.RawMessage
			if raw, ok := agent[role.ID]; ok {
				_ = json.Unmarshal(raw, &existing)
			}
			if existing == nil {
				existing = map[string]json.RawMessage{}
			}
			if role.System != "" {
				promptJSON, _ := json.Marshal(role.System)
				existing["prompt"] = promptJSON
			}
			if role.Description != "" {
				descJSON, _ := json.Marshal(role.Description)
				existing["description"] = descJSON
			}
			if role.Model != "" {
				modelJSON, _ := json.Marshal(role.Model)
				existing["model"] = modelJSON
			}
			if role.Mode != "" {
				modeJSON, _ := json.Marshal(role.Mode)
				existing["mode"] = modeJSON
			}
			if len(role.Tools) > 0 {
				existing["tools"] = role.Tools
			}
			entryJSON, err := json.Marshal(existing)
			if err != nil {
				return fmt.Errorf("agent-config writer: marshal agent role %s: %w", role.ID, err)
			}
			agent[role.ID] = entryJSON
		}
		agentJSON, err := json.Marshal(agent)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal agent: %w", err)
		}
		cfg["agent"] = agentJSON
	}

	// Render the external_directory rules (operator allowed-dirs + the
	// platform permission-tier floor) into the TOP-LEVEL permission key.
	//
	// TIER-RULING WIRE FINDING (live-proven on pinned 1.18.15): the harness
	// reads ONLY the top-level `permission` config — the historical
	// `mode.permissions` shape this writer used is INERT (a boot with
	// mode.permissions rules evaluates the default ask; the same rules
	// under top-level permission deny). The allowedDirs prompt-suppression
	// shipped in the mode shape has therefore been silently not applying;
	// this render moves both it and the new tier floor to the live key.
	// The legacy mode block captured from loadExisting is preserved
	// verbatim (never regenerated here) and its injected external_directory
	// entries are swept on rebuild so upgraded pods drop the dead rules.
	{
		perm := make(map[string]json.RawMessage)
		if len(w.permissionRaw) > 0 {
			_ = json.Unmarshal(w.permissionRaw, &perm)
			if perm == nil {
				perm = map[string]json.RawMessage{}
			}
		}

		extDir := map[string]string{}
		if raw, ok := perm["external_directory"]; ok {
			_ = json.Unmarshal(raw, &extDir) // bare string / null → nil: floor replaces
		}
		if extDir == nil {
			extDir = map[string]string{}
		}
		// Floor dominance at the ARTIFACT ingress (r5): the artifact is
		// agent-writable by the threat model (the bare-string self-tamper
		// conversion) — a seeded allow that reopens a tier deny must not
		// re-render, exactly as if it had arrived through the operator
		// source. Non-reopening entries survive (render idempotency: a
		// prior legit render re-renders); ask/deny values are not
		// weakenings and survive.
		for k, v := range extDir {
			if v == "allow" && allowReopensTierDeny(k) {
				delete(extDir, k)
			}
		}
		for _, p := range w.allowedDirs {
			// Floor dominance (r4): DROP any operator allow that can
			// match a path a tier deny governs — not just exact-key
			// collisions: under findLast a deeper pattern
			// ("/etc/latency/*") would sort after the deny ("/etc/*")
			// and WIN, reopening it. See allowReopensTierDeny for the
			// soundness argument.
			if allowReopensTierDeny(p) {
				// Deterministic drop, pinned by
				// TestConfigWriter_RenderDropsReopeningOperatorAllows;
				// the writer carries no logger by design (the adapter
				// owns logging) — the drop is visible as the pattern's
				// absence from the rendered config.
				continue
			}
			extDir[p] = "allow"
		}
		// The floor is applied AFTER the surviving operator allows:
		// exact-key collisions resolve to the TIER, and self-tampered
		// tier values are restored every rebuild.
		for k, v := range platformPermissionTiers {
			extDir[k] = v
		}
		extDirJSON, err := json.Marshal(extDir)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal external_directory: %w", err)
		}
		perm["external_directory"] = extDirJSON
		permJSON, err := json.Marshal(perm)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal permission: %w", err)
		}
		cfg["permission"] = permJSON

		// The 2.x twin of the same floor (the 2.4.5 re-advance, #2255):
		// opencode 2.x rewrote the permission config — the 1.x
		// `permission` map (per-action pattern maps) became the `permissions`
		// ORDERED rule array ({action, resource, effect}, last match wins,
		// the "bash" action renamed "shell"). The V1 key above is INERT on
		// 2.x pods (upstream's migration note); without this twin the
		// platform's entire security floor — the credential-plane deny
		// tier — would silently not apply at a 2.x pin. BOTH keys ship in
		// the one artifact: each generation's harness reads its own and
		// ignores the other (1.x tolerates unknown top-level keys — the
		// schema pins no additionalProperties; 2.x normalizes the legacy
		// key harmlessly). The rules render from the SAME merged map in
		// the same sorted order, so the V1 findLast precedence and the V2
		// last-match-wins agree by construction.
		rules := PermissionRulesV2(extDir)
		rulesJSON, err := json.Marshal(rules)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal permissions (2.x rules): %w", err)
		}
		cfg["permissions"] = rulesJSON
	}

	// Preserve the captured mode block verbatim — it may carry unrelated
	// legacy fields; only sweep the dead injected external_directory the
	// prior writer shape wrote (the live key above now owns the rules).
	if len(w.modeRaw) > 0 {
		swept := stripInjectedExternalDirs(w.modeRaw, w.injectedDirs)
		swept = stripTierExternalDirs(swept)
		if string(swept) != "{}" && string(swept) != "" {
			cfg["mode"] = swept
		}
	}

	// Merge MCP servers into the top-level "mcp" section. Each server
	// becomes one named entry. Remote transports (http/sse) render as
	// opencode "remote"; stdio renders as "local". The staged source is
	// authoritative: when at least one server is staged, the section is
	// exactly the staged list (a credential reload re-stages the full
	// workspace set). With no staged source, the section captured from
	// the existing file in loadExisting is re-emitted verbatim — a
	// no-MCP workspace with no on-disk section produces byte-equivalent
	// output to the pre-Epic-53 writer.
	if len(w.mcpServers) > 0 {
		mcp := make(map[string]json.RawMessage, len(w.mcpServers))
		for _, srv := range w.mcpServers {
			// Convert MCPServerEntry → StagedMCPServer → shared renderer.
			// This is the single render path shared with the materialize subcommand.
			staged := dsecrets.StagedMCPServer{
				Name: srv.Name, Transport: srv.Transport, URL: srv.URL,
				Command: srv.Command, Args: srv.Args, TimeoutMs: srv.TimeoutMs,
				Env: srv.Env, Headers: srv.Headers,
			}
			entry := dsecrets.RenderOpencodeMCPServerEntry(staged)
			entryJSON, err := json.Marshal(entry)
			if err != nil {
				return fmt.Errorf("agent-config writer: marshal mcp server %q: %w", srv.Name, err)
			}
			mcp[srv.Name] = entryJSON
		}
		mcpJSON, err := json.Marshal(mcp)
		if err != nil {
			return fmt.Errorf("agent-config writer: marshal mcp section: %w", err)
		}
		cfg["mcp"] = mcpJSON
	} else if len(w.mcpRaw) > 0 {
		cfg["mcp"] = w.mcpRaw
	}

	// Re-emit the captured user plugin section verbatim. The pre-marshal
	// hook may then APPEND platform entries to it (concat + dedup — the
	// harness merges config plugin arrays the same way, but our file is
	// rebuilt whole, so the merge happens here).
	if len(w.pluginRaw) > 0 {
		cfg["plugin"] = w.pluginRaw
	}

	// preMarshalHook lets the caller (agentd) inject entries that this
	// package must not know about — e.g. the built-in admin MCP server
	// pointing at agentd's own port. The hook runs after all internal
	// sources are merged and before final marshal.
	if w.preMarshalHook != nil {
		w.preMarshalHook(cfg)
	}

	output, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("agent-config writer: marshal config: %w", err)
	}

	// The ONE entry write, routed through the delivery store: the
	// sidecar-owned target in farm mode (the harness path is a link,
	// never a write coordinate in a user-writable dir), today's path
	// in flat mode — and either way the per-entry conflict discipline
	// (a foreign-owned blocker is a TYPED conflict + quarantine
	// escalation, never a raw rename failure).
	return w.store.WriteEntry(agentConfigFileBase, output, 0o640)
}

// resolveModelLocked resolves the model source against the rendered
// provider map — the writer-side twin of the boot resolver
// (resolveModelWithProvider, cmd/workspace-agentd/secrets.go): a
// qualified "providerID/modelID" requires the provider entry to exist
// in THIS render and an allowlisted provider to CLAIM the model
// (first-party providers render no allowlist — catalog-sourced — so
// existence stands); a flat id is claimed by the first provider whose
// models map lists it. Split on the FIRST "/" (opencode's routing
// convention; the empty-tail guard rejects the 2026-08-16 incident's
// own parse shape).
func (w *ConfigWriter) resolveModelLocked(providers map[string]json.RawMessage) (provider, modelID string, ok bool) {
	if w.model == "" || len(providers) == 0 {
		return "", "", false
	}
	if idx := strings.Index(w.model, "/"); idx > 0 && idx < len(w.model)-1 {
		wantProv, wantModel := w.model[:idx], w.model[idx+1:]
		raw, exists := providers[wantProv]
		if !exists {
			return "", "", false
		}
		var entry struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			return "", "", false
		}
		if len(entry.Models) == 0 {
			// No allowlist rendered: first-party (catalog-sourced) —
			// config-side verification cannot enumerate the models;
			// existence stands (the boot resolver's rule verbatim).
			return wantProv, wantModel, true
		}
		if _, found := entry.Models[wantModel]; found {
			return wantProv, wantModel, true
		}
		return "", "", false
	}
	// Flat: the first provider (sorted — deterministic) whose models map
	// claims the id qualifies it.
	ids := make([]string, 0, len(providers))
	for id := range providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		var entry struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(providers[id], &entry) != nil {
			continue
		}
		if _, found := entry.Models[w.model]; found {
			return id, w.model, true
		}
	}
	return "", "", false
}

// availableCatalog renders the provider/model set the render carries —
// the "available" half of the unresolved-model error, so the operator
// sees what IS servable next to the id that is not. Deterministic
// (sorted providers, sorted models); a provider without a rendered
// allowlist shows as "<id>/<catalog-sourced>".
func availableCatalog(providers map[string]json.RawMessage) []string {
	ids := make([]string, 0, len(providers))
	for id := range providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		var entry struct {
			Models map[string]json.RawMessage `json:"models"`
		}
		if json.Unmarshal(providers[id], &entry) != nil || len(entry.Models) == 0 {
			out = append(out, id+"/<catalog-sourced>")
			continue
		}
		mids := make([]string, 0, len(entry.Models))
		for mid := range entry.Models {
			mids = append(mids, mid)
		}
		sort.Strings(mids)
		for _, mid := range mids {
			out = append(out, id+"/"+mid)
		}
	}
	return out
}

// Apply implements agent.AgentConfigWriter. It is the seam platform code
// uses after construction; it never calls the SetX methods directly.
//
// Each non-nil field on in updates one source on the writer. A nil field
// leaves the writer's existing state for that source unchanged. A non-nil
// pointer to a zero-value struct clears the source (where meaningful).
//
// After merging the input, Apply calls rebuildLocked to render and write
// the full config atomically. Returns (true, nil) on success — opencode
// does not hot-reload its config file, so every successful Apply requires
// the process to be restarted for the change to take effect. A future
// agent that hot-reloads returns false from its Apply; platform code
// branches on the bool and skips the restart.
//
// Thread-safety: Apply holds w.mu across the entire merge + write cycle
// so concurrent Apply / Rebuild / SetX calls serialize. Two concurrent
// Apply calls cannot interleave such that one caller's update is lost
// (Rule 11 F1: atomicity is part of the Apply contract, not just the
// write step).
//
// The opencode-specific rendering (deep-merge semantics, $schema URL,
// disabled_providers, the opencode-relay provider block, the agent.build
// prompt merge, the top-level permission.external_directory merge, the
// mcp section) is owned by this method and rebuildLocked — none of it leaks
// through the agent.AgentConfigInput type. Platform code calls Apply and
// reacts to restartRequired; it does not know WHY a restart is needed.
func (w *ConfigWriter) Apply(in agent.AgentConfigInput) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	// Capture prior source state so we can roll back if rebuildLocked
	// fails. A failed Apply must leave the writer's in-memory state
	// unchanged — otherwise HasRelay() would return true after a
	// failed relay Apply, breaking the readyz + relay-injector
	// short-circuits that gate on it. The on-disk file is unchanged
	// (rebuildLocked's atomic rename either fully succeeds or never
	// replaces the target); only in-memory state needs the rollback.
	prevProviderRaw := w.providerRaw
	prevModel := w.model
	prevRelay := w.relay
	prevMCPServers := w.mcpServers
	prevMCPRaw := w.mcpRaw
	prevAdminPrompt := w.adminPrompt
	prevAllowedDirs := w.allowedDirs
	prevAgentRaw := w.agentRaw
	prevModeRaw := w.modeRaw
	prevPermissionRaw := w.permissionRaw
	prevInjectedDirs := w.injectedDirs
	rollback := func() {
		w.providerRaw = prevProviderRaw
		w.model = prevModel
		w.relay = prevRelay
		w.mcpServers = prevMCPServers
		w.mcpRaw = prevMCPRaw
		w.adminPrompt = prevAdminPrompt
		w.allowedDirs = prevAllowedDirs
		w.agentRaw = prevAgentRaw
		w.modeRaw = prevModeRaw
		w.permissionRaw = prevPermissionRaw
		w.injectedDirs = prevInjectedDirs
	}

	if in.Providers != nil {
		if len(in.Providers.Providers) > 0 {
			if err := w.setProvidersLocked(in.Providers.Providers); err != nil {
				rollback()
				return false, fmt.Errorf("agent-config writer Apply: set providers: %w", err)
			}
		} else {
			// Clear: a non-nil pointer with an empty Providers slice
			// drops the provider source entirely.
			w.providerRaw = nil
		}
	}

	if in.Model != nil {
		// Empty string = clear (matches Apply semantics elsewhere).
		w.model = string(*in.Model)
	}

	if in.Relay != nil {
		if in.Relay.URL != "" {
			w.relay = &relaySource{
				url:    in.Relay.URL,
				models: relayModelsFromAgent(in.Relay.Models),
			}
		} else {
			// Clear: a non-nil pointer with empty URL drops the relay
			// source. Distinct from nil = leave unchanged.
			w.relay = nil
		}
	}

	if in.MCPServers != nil {
		// A staged MCP input (even an empty clear) supersedes the
		// section captured from disk — staged state is authoritative.
		w.mcpRaw = nil
		if len(in.MCPServers.Servers) > 0 {
			w.mcpServers = mcpServersFromAgent(in.MCPServers.Servers)
		} else {
			// Clear: a non-nil pointer with empty Servers drops the
			// MCP source entirely.
			w.mcpServers = nil
		}
	}

	// AdminPrompt / AllowedDirs are first-class sources (US-65.9
	// increment 2): construction may seed them from the bootstrap
	// side-car files; Apply updates them thereafter with the same
	// pointer semantics as every other source. Non-nil input makes the
	// source authoritative: keys the writer previously rendered are
	// stripped from the captured raw sections first, so replace/clear
	// take effect on the output even when this writer was constructed
	// over an already-rendered file (the post-boot-normalize pod state).
	if in.AdminPrompt != nil {
		w.adminPrompt = in.AdminPrompt.Text
		w.agentRaw = stripBuildPrompt(w.agentRaw)
	}
	if in.AllowedDirs != nil {
		dirs := sanitizeAllowedDirs(in.AllowedDirs.Dirs)
		w.modeRaw = stripInjectedExternalDirs(w.modeRaw, w.injectedDirs)
		w.permissionRaw = stripFlatInjectedExternalDirs(w.permissionRaw, w.injectedDirs)
		w.allowedDirs = dirs
		w.injectedDirs = dirs
	}

	if err := w.rebuildLocked(); err != nil {
		var conflictErr *agent.ConfigApplyError
		if errors.As(err, &conflictErr) {
			// Typed per-entry conflict (the cross-uid class): the entry
			// did not land and the OLD bytes survive on disk, so the
			// running harness keeps its in-memory config while the
			// level-triggered retry (with the uid-1000 quarantine
			// escalation) converges the file. The rollback keeps the
			// single-entry shape honest (HasRelay never reports a relay
			// whose config never landed); the error rides out TYPED so
			// the batch caller treats it like ErrPartialFailure — loud,
			// surfaced, never a whole-batch failure.
			rollback()
			return false, err
		}
		rollback()
		return false, fmt.Errorf("agent-config writer Apply: rebuild: %w", err)
	}

	return true, nil
}

// setProvidersLocked is SetProviders without the lock acquire. Caller
// must hold w.mu. Used by Apply to keep the merge+write atomic.
//
// The entries are rendered through the SAME internal structs
// FormatOpenCodeConfig uses (opencodeProvider & co.), with its render
// rules verbatim: npm is set iff BaseURL is non-empty (the
// OpenAI-compatible SDK pairing), options fields are omitempty, a
// model's limit block is emitted only when BOTH values are non-zero
// (opencode's schema requires the pair), attachment is the tri-state
// pointer, and duplicate IDs are last-wins (map assignment — the
// formatter's cfg.Provider[p.Slug] rule). Render parity with the
// formatter is pinned by TestApply_ProviderEntries_ByteParityWithFormatter.
func (w *ConfigWriter) setProvidersLocked(entries []agent.ProviderEntry) error {
	if len(entries) == 0 {
		// Clear: empty slice drops the provider source (Apply's
		// non-nil-pointer-to-zero-value contract).
		w.providerRaw = nil
		return nil
	}
	providers := make(map[string]json.RawMessage, len(entries))
	for _, e := range entries {
		raw, err := json.Marshal(openCodeProviderFromEntry(e))
		if err != nil {
			return fmt.Errorf("agent-config writer: render provider %s: %w", e.ID, err)
		}
		providers[e.ID] = raw
	}
	raw, err := json.Marshal(providers)
	if err != nil {
		return fmt.Errorf("agent-config writer: marshal provider map: %w", err)
	}
	w.providerRaw = raw
	return nil
}

// openCodeProviderFromEntry renders one agent-neutral ProviderEntry
// into the opencode provider-map value — formatConfig's per-provider
// render, shared shape (the struct tags in format.go are the wire
// format; field order there is the emit order).
func openCodeProviderFromEntry(e agent.ProviderEntry) *opencodeProvider {
	if e.IsIRSABacked {
		// Bedrock-via-IRSA (bedrock-irsa-design-sketch.md §2 "Adapter
		// detection" / "Resolve the open verification item"): opencode's
		// built-in `amazon-bedrock` provider authenticates via the AWS
		// SDK's default credential provider chain — the same chain IRSA
		// satisfies for free via AWS_ROLE_ARN/AWS_WEB_IDENTITY_TOKEN_FILE
		// env vars on the pod, with zero plugin-side credential config.
		// Confirmed from real upstream evidence, not guessed:
		//   - github.com/anomalyco/opencode#31147 (opencode 1.16
		//     regression report): the WORKING config shape for
		//     amazon-bedrock is exactly {"options":{"region":"..."}} —
		//     no apiKey, no accessKeyId/secretAccessKey — "along with
		//     the proper AWS profile set up". The regression itself was
		//     a Bun bundling bug breaking @aws-sdk/credential-providers'
		//     fromNodeProviderChain (the AWS SDK default credential
		//     chain) on dev builds; fixed by 1.16.2. This confirms the
		//     INTENDED design is default-chain resolution with region
		//     as the only required option, not that the field is
		//     unsupported.
		// No apiKey/baseURL block at all — rendering an empty
		// options.apiKey would be worse than omitting it (a reader
		// could mistake "" for a real, if-empty, credential field;
		// omitting the key entirely matches "nothing to render" the
		// same way AuthStoreDelivered's skip does for the zen kind).
		//
		// The model map below still renders (formatConfig parity —
		// TestApply_IRSABedrock_ByteParityWithFormatter): until
		// 2026-12-27 this branch returned region-only and dropped the
		// seeded credential's models, so a runtime re-render lost the
		// boot render's model list and opencode fell back to its own
		// catalog to know e.g. global.openai.gpt-6.2-sol exists. The
		// render is vendor-neutral by construction: no npm override
		// (BaseURL is always empty here, so the built-in
		// @ai-sdk/amazon-bedrock package serves every Bedrock vendor)
		// and no per-model options beyond the declared name/limit/
		// attachment — nothing Anthropic-only is ever emitted.
		op := &opencodeProvider{
			Options: opencodeOptions{Region: e.Region},
		}
		op.Models = openCodeModelsFromEntry(e.Models)
		return op
	}

	op := &opencodeProvider{
		Options: opencodeOptions{
			APIKey:  e.APIKey,
			BaseURL: e.BaseURL, // empty string is omitted via omitempty
		},
	}

	// Providers with a custom BaseURL are OpenAI-compatible third-party
	// endpoints (e.g. LiteLLM proxies). Set npm so opencode uses the
	// @ai-sdk/openai-compatible SDK, which calls /v1/chat/completions.
	// Without this, built-in provider IDs like "openai" trigger opencode's
	// first-party OpenAI SDK which calls /v1/responses — a path that most
	// LiteLLM proxies don't expose.
	if e.BaseURL != "" {
		op.NPM = "@ai-sdk/openai-compatible"
	}

	op.Models = openCodeModelsFromEntry(e.Models)
	return op
}

// openCodeModelsFromEntry renders a ProviderEntry's declared model list
// into the opencode provider's models map (nil when none are declared,
// so the key is omitted). Shared by the IRSA and key-backed branches of
// openCodeProviderFromEntry; mirrors formatConfig's per-model render.
func openCodeModelsFromEntry(models []agent.ProviderModelEntry) map[string]*opencodeModel {
	if len(models) == 0 {
		return nil
	}
	out := make(map[string]*opencodeModel, len(models))
	for _, m := range models {
		om := &opencodeModel{}
		if m.Name != "" {
			om.Name = m.Name
		}
		// Credential-declared attachment capability (probe-verified
		// 2026-10-05): opencode's schema accepts a per-model
		// `attachment` boolean and surfaces it in
		// /config/providers capabilities.attachment. nil stays
		// omitted — undeclared is a valid state (opencode's own
		// catalog decides for models it knows).
		if m.Attachment != nil {
			om.Attachment = m.Attachment
		}
		// opencode's published JSON Schema requires BOTH context and
		// output when `limit` is present (required: ["context", "output"],
		// additionalProperties: false). Emitting a partial block makes
		// opencode reject the entire config with SchemaError, so we omit
		// the whole block when either value is missing. Re-validate against
		// https://opencode.ai/config.json before relaxing this rule.
		if m.ContextLimit > 0 && m.OutputLimit > 0 {
			om.Limit = &opencodeModelLimit{
				Context: m.ContextLimit,
				Output:  m.OutputLimit,
			}
		}
		out[m.ID] = om
	}
	return out
}

// relayModelsFromAgent converts the agent-layer RelayModel slice to the
// opencode-layer type. The two are structurally identical; the conversion
// exists so the agent.AgentConfigWriter seam does not export the
// opencode-specific type.
func relayModelsFromAgent(in []agent.RelayModel) []RelayModel {
	if len(in) == 0 {
		return nil
	}
	out := make([]RelayModel, len(in))
	for i, m := range in {
		out[i] = RelayModel{
			ID:           m.ID,
			Name:         m.Name,
			ContextLimit: m.ContextLimit,
			OutputLimit:  m.OutputLimit,
		}
	}
	return out
}

// mcpServersFromAgent converts the agent-layer MCPServerEntry slice to
// the opencode-layer type. Same rationale as relayModelsFromAgent.
func mcpServersFromAgent(in []agent.MCPServerEntry) []MCPServerEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]MCPServerEntry, len(in))
	for i, s := range in {
		out[i] = MCPServerEntry{
			Name:      s.Name,
			Transport: s.Transport,
			URL:       s.URL,
			Command:   s.Command,
			Args:      s.Args,
			TimeoutMs: s.TimeoutMs,
			Env:       s.Env,
			Headers:   s.Headers,
		}
	}
	return out
}

// buildRelayProviderEntry builds the JSON for the opencode-relay provider
// entry that gets merged into the provider map.
//
// The relay entry shape:
//
//	{
//	  "name": "OpenCode Zen (Free)",
//	  "npm": "@ai-sdk/openai-compatible",
//	  "options": {"baseURL": "<relayURL>", "apiKey": "public"},
//	  "models": {"<id>": {"name": "...", "limit": {"context": ..., "output": ...}}}
//	}
func buildRelayProviderEntry(relayURL string, models []RelayModel) (json.RawMessage, error) {
	type modelLimit struct {
		Context int `json:"context,omitempty"`
		Output  int `json:"output,omitempty"`
	}
	type modelEntry struct {
		Name  string     `json:"name"`
		Limit modelLimit `json:"limit,omitempty"`
	}
	modelMap := make(map[string]modelEntry, len(models))
	for _, m := range models {
		modelMap[m.ID] = modelEntry{
			Name:  m.Name,
			Limit: modelLimit{Context: m.ContextLimit, Output: m.OutputLimit},
		}
	}

	type options struct {
		BaseURL string `json:"baseURL"`
		APIKey  string `json:"apiKey"`
	}
	type provider struct {
		Name    string                `json:"name"`
		NPM     string                `json:"npm"`
		Options options               `json:"options"`
		Models  map[string]modelEntry `json:"models"`
	}

	entry := provider{
		Name: "OpenCode Zen (Free)",
		NPM:  "@ai-sdk/openai-compatible",
		Options: options{
			BaseURL: relayURL,
			APIKey:  "public",
		},
		Models: modelMap,
	}
	return json.Marshal(entry)
}
