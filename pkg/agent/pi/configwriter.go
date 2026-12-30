// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pi owns the pi coding-agent (earendil-works/pi) config surface
// behind the agent.AgentConfigWriter seam.
//
// Containment (Epic 65 / Rule 12, mirroring pkg/agent/opencode): every
// byte of pi config-shape knowledge — models.json's providers object,
// mcp.json's mcpServers shape, auth.json's api_key entries,
// APPEND_SYSTEM.md, settings.json's defaultProvider/defaultModel — lives
// in this package. Platform code constructs a ConfigWriter via
// NewConfigWriter and holds it as an agent.AgentConfigWriter; it never
// learns what the rendered files look like.
//
// pi's whole config surface relocates with one env var — "Set its
// location with the PI_CODING_AGENT_DIR environment variable"
// (configuration.md) — and every write target of this writer sits under
// that single directory, satisfying readOnlyRootFilesystem exactly as the
// opencode writer's single agent-config.json does. The writer takes the
// directory (not individual paths) as its construction parameter.
//
// Source mapping (AgentConfigInput → pi files):
//
//   - Providers  → models.json custom-endpoint provider entries
//     (baseUrl + api "openai-completions" + apiKey + models[]) for
//     entries the formatter rendered with a baseURL, and auth.json
//     {"type":"api_key"} entries for first-party keys (baseURL empty —
//     pi's built-in catalog already knows the provider; only the
//     credential is missing).
//   - Relay      → a models.json provider entry under the same
//     "opencode-relay" id the opencode writer uses, with the free model
//     list as models[].
//   - Model      → settings.json defaultProvider/defaultModel (the
//     "providerID/modelID" selection split on the first "/"), with
//     ModelResolutionWarning parity (below).
//   - Web access (the platform default, #2464) → settings.json
//     `packages` (the pi-web-access declaration, pinned exact) +
//     `defaultTools` (+web_search/+fetch_content), filled ONLY for keys
//     the captured settings don't already carry (the #2348 hand-written
//     contract — a user's own keys survive verbatim and own the key).
//     pi v1.8.0 has no built-in web tools; the opencode leg's websearch
//     capability (its native /api/websearch API) is matched on the pi
//     side through pi's package mechanism — see webAccessPackageSpec.
//   - MCPServers → mcp.json mcpServers entries (stdio: command/args/env;
//     http/sse: url/headers; timeoutMs converted to pi's integer
//     SECONDS timeout).
//   - AdminPrompt → APPEND_SYSTEM.md. The append form is deliberate:
//     SYSTEM.md REPLACES pi's default system prompt, which carries the
//     harness's own operational instructions; the platform prompt is
//     additive control-surface content, so APPEND_SYSTEM.md ("Adds
//     instructions to Pi's system prompt", configuration.md) is its
//     natural home. SYSTEM.md is never written.
//   - AllowedDirs → accepted and DROPPED. pi has no permission system
//     ("Pi does not include a built-in permission system for restricting
//     filesystem, process, network, or credential access", README) —
//     the §1.5 scoping ruling (pi-integration report): the sandbox is
//     the boundary. Apply still succeeds so existing callers (secrets
//     pipeline) work unmodified.
//
// restartRequired matrix (the seam contract, agentconfig.go:60-63: "A
// future agent that hot-reloads returns false and the platform's restart
// machinery no-ops"):
//
//   - Providers  → true. Credentials land in auth.json, whose !command
//     keys "run the command when the key is first needed and cache its
//     standard output for the process lifetime" (providers.md) —
//     restart-bounded, exactly like opencode's auth store.
//   - Relay      → false when the relay credential is delivered as a
//     dynamic models.json apiKey ("!command", "$VAR" or "${VAR}"):
//     "Commands in models.json run at request time and are not cached by
//     Pi" (models.md), so credential rotation needs no restart — the
//     pi hot-reload seam the agentconfig.go comment anticipated. A
//     literal apiKey (the "public" default, parity with the opencode
//     relay entry) or a relay clear returns true.
//   - Model / MCPServers / AdminPrompt → true: settings.json, mcp.json
//     and system-prompt resources are read at process/session start
//     (pi re-reads them on /reload or /model, neither of which exists
//     in the RPC mode the platform drives).
//
// ModelResolutionWarning parity (agentd.ModelResolutionWarningPath,
// pkg/agentd/types.go:75-86): pi's models.md Troubleshooting — custom
// models "remain unavailable ... until Pi can resolve credentials" — is
// the same failure class the 2026-08-16 incident fixed for opencode.
// The writer verifies the Model source against the provider set it
// renders (custom endpoints + first-party keys + relay; allowlisted
// providers must CLAIM the model) — tsk-cloven-loggia-thirsts, the
// 2026-12-13 incident: a model source CLAIMED by this writer lifetime
// (Apply with a non-nil Model) that does not resolve is a RENDER
// ERROR (agent.UnresolvedModelError, naming the id and the available
// catalog) — apply fails, files untouched, writer state rolled back.
// The omit-and-continue path this comment used to describe ("an
// unresolvable id is omitted from settings.json") is GONE: omitted
// config degrades silently to the harness default, and spawned
// workers run model-blind on it (the incident). A model source the
// writer INHERITED from disk (loadExisting — a prior lifetime's
// verified selection) keeps the omit-and-record path: batch
// atomicity demands it (failing every render because a rotated
// provider batch orphaned the inherited selection would wedge the
// boot before the model leg could re-claim), and the degradation is
// still loud — the default keys leave settings.json, the
// model-resolution-warning.json marker INSIDE the agent directory
// records the failed selection (healthz relays it into the
// AgentHealthy condition), and ModelSourceRouted reports the
// unresolvable id (statusz models leg + the board spawner's spawn
// pre-flight gate, which refuses to mint a worker session on it).
// The marker self-clears when a later render resolves the selection
// (e.g. the relay injector succeeded).

package pi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/lenaxia/llmsafespaces/pkg/agent"
	"github.com/lenaxia/llmsafespaces/pkg/agent/configdelivery"
)

// relayProviderID is the models.json provider id the relay renders under.
// Deliberately identical to the opencode writer's provider map key so
// cross-harness code (relay injector, statusz, HasRelay probing) sees one
// vocabulary.
const relayProviderID = "opencode-relay"

// defaultRelayAPIKey mirrors the opencode relay injector's dummy
// credential: the self-hosted relay fleet routes free-tier requests
// anonymously and ignores the bearer value, so "public" (opencode parity)
// is the neutral default. Clusters that front the relay with a real
// credential override it via WithRelayAPIKey — preferably with a
// "!command" or "${VAR}" form, which additionally makes relay
// re-application restart-free (see the restartRequired matrix above).
const defaultRelayAPIKey = "public"

// modelsSchemaURL is pi's published models.json schema (editor
// validation; models-configuration.md).
const modelsSchemaURL = "https://pi.dev/schemas/models.schema.json"

// authTypeAPIKey is auth.json's API-key credential discriminator
// (providers.md: {"<provider>": {"type": "api_key", "key": "..."}}).
const authTypeAPIKey = "api_key"

// openaiCompletionsAPI is pi's api discriminator for OpenAI-compatible
// /v1/chat/completions endpoints (models-configuration.md) — what every
// custom-endpoint provider the platform stages renders as, the same
// endpoint class the opencode formatter's "@ai-sdk/openai-compatible"
// npm marker selects.
const openaiCompletionsAPI = "openai-completions"

// webAccessPackageSpec is the pi package the platform's default
// settings.json render declares to source the web-search/web-fetch
// tools (#2464). pi v1.8.0 — the pinned harness — ships NO built-in web
// tools (built-ins are read/bash/powershell/edit/write/grep/find/ls
// plus the codemode/tool_search built-in extensions; verified against
// the pinned release tree), so the capability rides pi's own package
// mechanism (settings.md Resources: `packages`): pi-web-access, the
// canonical pi web package (search + URL fetching; zero-config keyless
// providers; referenced by pi's own coding-agent changelog as the
// web-access package). Spec pinned to the exact npm version per pi's
// own pin semantics ("Versioned npm specifications are pinned") and the
// platform's supply-chain posture (every third-party artifact rides a
// pin — the pi binary, the tla2tools jar); a bump is a deliberate,
// re-validated change, never a float. pi installs the package at
// startup and warns-and-skips fail-soft loud when the registry is
// unreachable (packages.md) — an offline pod keeps booting.
const webAccessPackageSpec = "npm:pi-web-access@0.49.0"

// webAccessDefaultTools names the web-search/web-fetch tools the
// platform's default settings.json render activates, in pi's
// defaultTools vocabulary ("+name adds a tool"; a list of only +name
// entries changes the inherited selection instead of replacing it, so
// pi's own read/bash/edit/write defaults stay). Names are pi-web-
// access's registered tool names — the issue's "web-search + web-fetch"
// capability in pi's concrete tool vocabulary.
var webAccessDefaultTools = []string{"+web_search", "+fetch_content"}

// modelResolutionWarningFile matches the base name of
// agentd.ModelResolutionWarningPath ("/sandbox-runtime/
// model-resolution-warning.json"). Duplicated as a literal so this
// package does not import pkg/agentd (import direction: pkg/agent must
// stay below the agentd packages that consume it). The marker defaults
// INSIDE the agent directory — as writable as the config files
// themselves; a beside-the-dir default fails fatally whenever the
// agent dir is mounted at a volume root (the /pi-agent topology: the
// container root is read-only, so every Apply died at the marker step
// — the 2026-12-05 pi incident). Callers that colocate the marker
// elsewhere pass WithModelResolutionWarningPath.
const modelResolutionWarningFile = "model-resolution-warning.json"

// renderManifestFile records the last COMPLETED render's per-file
// receipts (sha256 of the rendered bytes, "absent" for removed files,
// "unmanaged" for pi-owned files the render leaves alone) — the
// substrate of the landed-where-read invariant (#2164 scope 3,
// Am. 3b). It is platform bookkeeping, not pi config: pi reads only
// its known files and ignores this one (the same inert-extra property
// as the model-resolution marker). Written LAST in every render, so
// the manifest on disk always describes a render whose every file
// write completed; a restart between per-file atomic writes leaves
// the PREVIOUS manifest describing files that are now a mix of two
// renders — the hash mismatch is the detectable tear, and the next
// Apply's full re-render heals it observably.
const renderManifestFile = ".llmsafespaces-render.json"

// Render manifest receipt sentinels (distinct from any hex digest).
const (
	receiptAbsent    = "absent"
	receiptUnmanaged = "unmanaged"
	// receiptConflict marks an entry whose write was refused this
	// render (the typed conflict class: cross-uid unreplaceable, or
	// the write-failed class). The landed check reports it as Torn —
	// honest: the render's bytes did NOT land where pi reads.
	receiptConflict = "conflict"
)

// piConfigFileNames are the files this writer renders that pi (the
// harness) reads — the manifest's receipt set. The model-resolution
// warning marker is platform-internal (pi never reads it) and is
// deliberately NOT certified.
var piConfigFileNames = [5]string{"models.json", "auth.json", "mcp.json", "settings.json", "APPEND_SYSTEM.md"}

// ConfigWriterOption configures a ConfigWriter at construction.
type ConfigWriterOption func(*ConfigWriter)

// WithConfigStore arms the cross-uid delivery discipline (the
// 2026-12-13 incident fix, pkg/agent/configdelivery): the writer's
// file writes route through the store. A store with a target dir
// arms the symlink-delivery farm (Apply writes ONLY the
// sidecar-owned targets; the harness-dir paths become links — cross-
// uid unlink contention becomes structurally impossible); a flat
// store keeps today's coordinate and applies per-entry fail-soft +
// the quarantine escalation (defense in depth). The store's
// escalator is the uid-1000 supervisor side. Without this option the
// writer constructs its own flat store over dir (no escalation) —
// same-uid single-container behavior plus the typed conflict
// surface.
func WithConfigStore(store *configdelivery.Store) ConfigWriterOption {
	return func(w *ConfigWriter) { w.store = store }
}

// WithAdminPromptPath sets the path to the admin-configured system prompt
// file (written by the agentd bootstrap subcommand). The writer reads it
// once at construction and renders it as APPEND_SYSTEM.md. Empty (the
// default) means no admin-prompt source.
func WithAdminPromptPath(p string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.adminPromptPath = p }
}

// WithRelayAPIKey sets the credential string rendered into the relay
// provider entry's models.json apiKey. A leading "!" (command) or "$"
// (environment interpolation) makes the credential request-time-resolved
// by pi, which makes relay re-application restart-free; any other value
// is written literally. Default: "public" (opencode relay parity).
func WithRelayAPIKey(key string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.relayAPIKey = key }
}

// WithModelResolutionWarningPath overrides where the unresolvable-model
// marker is written. Default: <agent-dir>/model-resolution-warning.json
// (inside the directory the writer owns — safe wherever that dir is
// mounted, including volume roots with read-only parents).
func WithModelResolutionWarningPath(p string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.warnPathOverride = p }
}

// WithPlatformMCPEntry pins the platform's built-in MCP server entry
// (the llmsafespaces loopback the sidecar serves) into every mcp.json
// render — the pi twin of the opencode writer's pre-marshal hook
// (injectPlatformAgentConfig): staged servers and the captured raw
// section may come and go, but the platform entry is re-stamped on
// every render, so no Apply can silently drop it. A zero entry (empty
// Name) pins nothing.
func WithPlatformMCPEntry(entry agent.MCPServerEntry) ConfigWriterOption {
	return func(w *ConfigWriter) { w.platformMCP = entry }
}

// WithPlatformSkillPaths merges the platform's skill paths (files or
// directories pi scans for SKILL.md) into every settings.json render's
// "skills" list: a user's own entries stay, ours are appended once. A
// "skills" value that is not a string array is the user's shape and is
// left alone.
func WithPlatformSkillPaths(paths ...string) ConfigWriterOption {
	return func(w *ConfigWriter) { w.platformSkills = append(w.platformSkills, paths...) }
}

// providerSourceModel is one model of a provider source, at the writer's
// agent-neutral granularity (pi field names).
type providerSourceModel struct {
	ID      string
	Name    string
	Context int // pi contextWindow; 0 = undeclared
	Output  int // pi maxTokens; 0 = undeclared
	// ImageInput mirrors the credential-declared attachment capability:
	// true renders pi's "input": ["text","image"]; false/undeclared
	// stays omitted (pi's default is text-only input).
	ImageInput bool
}

// providerEntry is one provider from the Providers source, after parsing
// the platform-formatted bytes.
type providerEntry struct {
	ID string
	// BaseURL is the custom endpoint. Empty = first-party provider —
	// the credential lands in auth.json and no endpoint override is
	// rendered (pi's catalog already defines the provider).
	BaseURL string
	APIKey  string
	// API is the pi api discriminator; non-empty only for custom
	// endpoints parsed from a pi-native providers shape.
	API string
	// Models is the declared model list. nil = no allowlist declared
	// (first-party catalog-sourced); non-nil = the provider claims
	// exactly these ids (model resolution requires a claim).
	Models []providerSourceModel
}

// ConfigWriter is the single writer of pi's agent-dir config files within
// the agentd process, implementing agent.AgentConfigWriter. It holds the
// independent AgentConfigInput sources and renders every file from them
// on each Apply (full rewrite via temp-file + rename; each file is
// atomic, sources are merged under one lock).
//
// Thread-safe: Apply guards the whole merge+render+write cycle with mu,
// mirroring the opencode writer's Rule 11 F1 atomicity contract.
type ConfigWriter struct {
	mu  sync.Mutex
	dir string // pi agent dir (PI_CODING_AGENT_DIR target)

	// sources
	providers     []providerEntry // sorted by ID; nil = none
	model         string          // "providerID/modelID"; "" = none
	modelFromDisk bool            // the model source was inherited from
	// settings.json (loadExisting), never
	// claimed by this lifetime's Apply — the
	// render treats it as the batch-atomicity
	// carve-out (omit + marker, never a render
	// error); an Apply(Model) claim clears it
	modelCleared bool // this lifetime's Apply carried an
	// explicit EMPTY Model selection (a clear) — the one no-source
	// state that is evidence the failed selection no longer applies
	// (the model-resolution marker's removal precondition; absence of
	// a source alone is NOT evidence of heal — the review round 0
	// pi-bootstamp finding).
	relay       *agent.RelayState // nil = no relay; URL "" = block present but unparseable (HasRelay sentinel)
	mcpServers  []agent.MCPServerEntry
	adminPrompt string

	// relayAPIKey is the credential rendered into the relay entry
	// (WithRelayAPIKey; default "public").
	relayAPIKey string

	// platformMCP is the platform's built-in MCP entry, re-stamped
	// into every mcp.json render (WithPlatformMCPEntry). Zero value =
	// none pinned.
	platformMCP agent.MCPServerEntry

	// platformSkills are skill paths merged into every settings.json
	// render's "skills" list (WithPlatformSkillPaths).
	platformSkills []string

	// captured state (construction-time disk reads, preserved across
	// renders unless a source supersedes them)
	authExtra    map[string]json.RawMessage // auth.json entries not owned by this writer (pi OAuth creds, unknown types)
	authExtrasOK bool                       // auth.json was absent or valid JSON at construction
	mcpRaw       map[string]json.RawMessage // on-disk mcpServers when no staged source has ever superseded it
	mcpOK        bool                       // mcp.json was absent or parseable at construction
	settingsRaw  map[string]json.RawMessage // settings.json minus the writer-owned model keys
	settingsOK   bool                       // settings.json was absent or valid JSON at construction

	// paths
	adminPromptPath  string
	warnPathOverride string

	// store is the cross-uid delivery discipline every file write
	// routes through (configdelivery.Store). Armed with a target dir
	// it is the symlink-delivery farm (writes land sidecar-owned,
	// never in the user-writable harness dir); flat otherwise. Never
	// nil after construction (NewConfigWriter installs a flat store
	// over dir when WithConfigStore is absent).
	store *configdelivery.Store
}

// NewConfigWriter creates the writer over a pi agent directory and seeds
// its sources from the files already on disk (written by the materialize
// subcommand / a prior writer lifetime / pre-boot relay injection), plus
// the admin-prompt side-car file. Absent or corrupt files mean the
// corresponding source starts empty — correct for zero-credential users;
// for auth.json/settings.json/mcp.json an unparseable file is LEFT ALONE
// (pi or the user owns it; the writer refuses to clobber what it cannot
// parse, and refuses to delete it too).
func NewConfigWriter(dir string, opts ...ConfigWriterOption) *ConfigWriter {
	w := &ConfigWriter{dir: dir, relayAPIKey: defaultRelayAPIKey}
	for _, opt := range opts {
		opt(w)
	}
	if w.store == nil {
		// Default: the flat discipline over the harness dir itself —
		// today's write coordinate, plus the per-entry fail-soft and
		// typed conflict surface (no escalation: a same-uid writer
		// needs none; a cross-uid caller arms WithConfigStore with an
		// escalator-bearing store).
		w.store = configdelivery.NewStore(dir, "", nil)
	}
	// The managed set is the writer's whole rendered surface: the
	// five pi-read files, plus the in-dir model-resolution marker
	// (the default warn coordinate — an overridden warn path is
	// outside the farm's reach and stays a direct write).
	w.store.Manage(piConfigFileNames[:]...)
	if w.warnPathOverride == "" {
		w.store.Manage(modelResolutionWarningFile)
	}
	w.loadExisting()
	w.loadAdminPrompt()
	return w
}

// HasRelay reports whether the writer's current state includes a relay
// block (applied via Apply, or discovered on disk at construction — the
// pre-boot-injection short-circuit the relay injector gates on).
func (w *ConfigWriter) HasRelay() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.relay != nil
}

// Apply implements agent.AgentConfigWriter. Each non-nil input field
// updates one source; nil leaves it unchanged; a non-nil pointer to a
// zero value clears it (see AgentConfigInput). After merging, every
// config file is re-rendered from the full source set.
//
// restartRequired is the per-source OR documented on the package: true
// for Providers (auth.json credentials are process-lifetime-cached),
// Model, MCPServers and AdminPrompt (startup-read files); false for
// Relay when its rendered apiKey is a dynamic credential reference pi
// re-resolves at request time. AllowedDirs is dropped (no pi-native
// permission surface) and contributes false.
//
// On a render error the writer's in-memory state rolls back so a retry
// re-renders the pre-Apply sources; files already written stay on disk
// (each individual file write is atomic; there is no cross-file
// transaction — the same class as the opencode writer, whose atomicity
// unit is the merge+write under the lock, not a filesystem transaction).
//
// Per-entry conflict doctrine (2026-12-13 incident): a file write that
// is refused (the cross-uid class: a foreign-owned settings.json in
// the shared sticky dir) is NOT a render error — the entry is
// isolated into a typed agent.ConfigFileConflict on the store,
// every other entry still lands, and Apply returns
// *agent.ConfigApplyError (errors.Is: agent.ErrConfigEntryConflict)
// with restartRequired still truthful for what DID land. The sources
// are NOT rolled back on that class: the level-triggered retry must
// re-render the SAME intent for the conflicted entry or the entry
// can never converge (the incident's whole-batch rollback is exactly
// the starvation being fixed). Build/marshal errors keep the rollback.
func (w *ConfigWriter) Apply(in agent.AgentConfigInput) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	prev := w.snapshotLocked()

	restart := false

	if in.Providers != nil {
		w.providers = providersFromAgentEntries(in.Providers.Providers)
		restart = true
	}

	if in.Model != nil {
		w.model = string(*in.Model)
		// A non-nil Model is a CLAIM by this writer lifetime (the
		// no-silent-fallback contract: claims verify against the render,
		// inherited sources do not — see the package comment).
		w.modelFromDisk = false
		// An empty selection is an explicit CLEAR — the one no-source
		// state that is evidence the failed selection no longer applies
		// (the model-resolution marker may be removed). Any other
		// no-source state (a fresh writer lifetime, a failed-and-
		// rolled-back claim) is NOT evidence of heal: the marker survives
		// it (writeModelResolutionMarker).
		w.modelCleared = w.model == ""
		restart = true
	}

	if in.Relay != nil {
		if in.Relay.URL != "" {
			rs := *in.Relay // copy; callers must not observe writer state by mutation
			rs.Models = append([]agent.RelayModel(nil), in.Relay.Models...)
			w.relay = &rs
		} else {
			// Clear: non-nil pointer with empty URL drops the source.
			w.relay = nil
		}
		restart = restart || relayRequiresRestart(w.relay, w.relayAPIKey)
	}

	if in.MCPServers != nil {
		// A staged input (even an empty clear) supersedes the captured
		// on-disk section — staged state is authoritative (opencode
		// writer parity). An explicitly staged source also takes
		// ownership of the file from an unparseable on-disk one (the
		// leave-alone rule guards against DELETING what the writer
		// cannot understand, not against explicit platform direction).
		w.mcpRaw = nil
		w.mcpOK = true
		if len(in.MCPServers.Servers) > 0 {
			w.mcpServers = append([]agent.MCPServerEntry(nil), in.MCPServers.Servers...)
		} else {
			w.mcpServers = nil
		}
		restart = true
	}

	if in.AdminPrompt != nil {
		w.adminPrompt = in.AdminPrompt.Text
		restart = true
	}

	// in.AllowedDirs: deliberately dropped — no pi-native equivalent
	// (permission-less harness, §1.5 ruling). Accepted so existing
	// callers work unmodified; contributes no restart.

	if err := w.renderLocked(); err != nil {
		var conflictErr *agent.ConfigApplyError
		if errors.As(err, &conflictErr) {
			// Partial landing: the typed conflict set rides out unwrapped
			// (errors.Is → ErrConfigEntryConflict), restartRequired stays
			// truthful, and the sources stay merged — the retry converges.
			return restart, err
		}
		w.restoreLocked(prev)
		return false, fmt.Errorf("pi config writer Apply: render: %w", err)
	}
	return restart, nil
}

// writerSnapshot captures the mutable writer state for Apply rollback.
type writerSnapshot struct {
	providers     []providerEntry
	model         string
	modelFromDisk bool
	modelCleared  bool
	relay         *agent.RelayState
	mcpServers    []agent.MCPServerEntry
	mcpRaw        map[string]json.RawMessage
	mcpOK         bool
	adminPrompt   string
}

func (w *ConfigWriter) snapshotLocked() writerSnapshot {
	return writerSnapshot{
		providers:     w.providers,
		model:         w.model,
		modelFromDisk: w.modelFromDisk,
		modelCleared:  w.modelCleared,
		relay:         w.relay,
		mcpServers:    w.mcpServers,
		mcpRaw:        w.mcpRaw,
		mcpOK:         w.mcpOK,
		adminPrompt:   w.adminPrompt,
	}
}

func (w *ConfigWriter) restoreLocked(s writerSnapshot) {
	w.providers = s.providers
	w.model = s.model
	w.modelFromDisk = s.modelFromDisk
	w.modelCleared = s.modelCleared
	w.relay = s.relay
	w.mcpServers = s.mcpServers
	w.mcpRaw = s.mcpRaw
	w.mcpOK = s.mcpOK
	w.adminPrompt = s.adminPrompt
}

// relayRequiresRestart decides the relay source's restartRequired
// contribution: a cleared relay leaves models.json (true); a literal
// apiKey is file-carried (true); a dynamic "!command" or "$VAR"/"${VAR}"
// key is re-resolved by pi at request time (models.md) — false.
func relayRequiresRestart(relay *agent.RelayState, apiKey string) bool {
	if relay == nil {
		return true
	}
	return !isDynamicCredential(apiKey)
}

// isDynamicCredential reports whether key is a pi request-time credential
// reference: a leading "!" (command) or "$" ($VAR / ${VAR}
// interpolation) per models.md "apiKey and header values can use $NAME
// or ${NAME} environment interpolation, a literal value, or a leading
// !command".
func isDynamicCredential(key string) bool {
	return strings.HasPrefix(key, "!") || strings.HasPrefix(key, "$")
}

// --- construction-time loading -----------------------------------------

// loadExisting seeds the writer's sources from the files in the agent
// directory. Silent on per-file errors: a missing file means an empty
// source; for auth.json/settings.json an UNPARSEABLE file sets the OK
// flag false so renders leave it alone instead of clobbering pi-owned
// state the writer does not understand.
func (w *ConfigWriter) loadExisting() {
	w.loadExistingModels()
	w.loadExistingAuth()
	w.loadExistingMCP()
	w.loadExistingSettings()
	w.loadExistingPrompt()
}

// loadExistingPrompt seeds the AdminPrompt source from a previously
// rendered APPEND_SYSTEM.md so the prompt survives writer
// re-construction (writer restart round-trip). The bootstrap side-car
// file (WithAdminPromptPath) is loaded after and takes precedence.
func (w *ConfigWriter) loadExistingPrompt() {
	if w.adminPrompt != "" {
		return
	}
	data, err := os.ReadFile(w.appendSystemPath())
	if err != nil || len(data) == 0 {
		return
	}
	w.adminPrompt = string(data)
}

// loadExistingModels seeds providers + relay from models.json. A relay
// entry discovered on disk sets the relay source even when partially
// unparseable (non-nil sentinel — HasRelay() must be true so the relay
// injector's pre-boot short-circuit works, opencode Phase D parity); an
// empty-URL sentinel renders nothing (renderLocked skips empty URLs).
func (w *ConfigWriter) loadExistingModels() {
	data, err := os.ReadFile(w.modelsPath())
	if err != nil || len(data) == 0 {
		return
	}
	var doc struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
			Models  []struct {
				ID            string   `json:"id"`
				Name          string   `json:"name"`
				ContextWindow int      `json:"contextWindow"`
				MaxTokens     int      `json:"maxTokens"`
				Input         []string `json:"input"`
			} `json:"models"`
		} `json:"providers"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return
	}

	entries := make([]providerEntry, 0, len(doc.Providers))
	for id, p := range doc.Providers {
		if id == relayProviderID {
			relay := &agent.RelayState{URL: p.BaseURL}
			for _, m := range p.Models {
				relay.Models = append(relay.Models, agent.RelayModel{
					ID:           m.ID,
					Name:         m.Name,
					ContextLimit: m.ContextWindow,
					OutputLimit:  m.MaxTokens,
				})
			}
			w.relay = relay
			continue
		}
		entry := providerEntry{ID: id, BaseURL: p.BaseURL, API: p.API, APIKey: p.APIKey}
		for _, m := range p.Models {
			pm := providerSourceModel{ID: m.ID, Name: m.Name, Context: m.ContextWindow, Output: m.MaxTokens}
			for _, in := range m.Input {
				if in == "image" {
					pm.ImageInput = true
				}
			}
			entry.Models = append(entry.Models, pm)
		}
		entries = append(entries, entry)
	}
	sortProviders(entries)
	w.providers = entries
}

// loadExistingAuth classifies auth.json entries and re-hydrates the
// provider set. Ownership rule (round-2 review, C1/C4): an entry the
// writer itself could have rendered — exactly {"type":"api_key"} with a
// non-empty key and no other fields (isWriterOwnedAPIKeyEntry) — is
// writer-owned regardless of whether the provider appears in
// models.json:
//
//   - a seeded provider with an empty APIKey (first-party providers
//     render models-only entries; their credential lives only here)
//     gets its key re-hydrated, completing the restart round-trip;
//   - an id absent from models.json (a first-party provider with no
//     declared model list renders nothing there) becomes a seeded
//     first-party providerEntry — so a later Providers clear or
//     key rotation can actually remove/replace the entry instead of
//     preserving it as an undeletable foreign extra forever.
//
// Everything else (pi-written OAuth credentials, degenerate or
// annotated api_key shapes the writer did not produce) is a foreign
// extra preserved verbatim. The relay id never hydrates (its
// credential rides models.json apiKey, never auth.json). In the
// platform context provider keys are platform-managed (headless RPC
// pi, materialize re-applies the full set each boot) — adopting
// type-api_key entries as writer-owned is the fail-closed direction
// for a platform-managed file. An unparseable file sets authExtrasOK
// false so renders leave it alone.
func (w *ConfigWriter) loadExistingAuth() {
	data, err := os.ReadFile(w.authPath())
	if err != nil {
		w.authExtrasOK = true // absent file: nothing to preserve, writer may create
		return
	}
	var auth map[string]json.RawMessage
	if json.Unmarshal(data, &auth) != nil {
		// Corrupt: pi owns this file; never write it.
		w.authExtrasOK = false
		return
	}
	w.authExtrasOK = true
	extras := make(map[string]json.RawMessage, len(auth))
	for k, v := range auth {
		if !isRelayID(k) && isWriterOwnedAPIKeyEntry(v) {
			var entry authEntryJSON
			_ = json.Unmarshal(v, &entry) // shape verified by the predicate
			if p := w.seededProvider(k); p != nil {
				if p.APIKey == "" {
					p.APIKey = entry.Key
				}
			} else {
				w.providers = append(w.providers, providerEntry{ID: k, APIKey: entry.Key})
			}
			continue
		}
		extras[k] = v
	}
	sortProviders(w.providers)
	w.authExtra = extras
}

// isWriterOwnedAPIKeyEntry reports whether raw is EXACTLY an entry this
// writer could have rendered: {"type":"api_key","key":"<non-empty>"} and
// nothing else. Anything else — an empty key (degenerate), extra fields
// (pi/user-authored annotations on an api_key shape) — is foreign and
// preserved verbatim as an extra, so the restart round-trip never
// silently rewrites or drops bytes the writer does not own (round-2
// review O2/O3).
func isWriterOwnedAPIKeyEntry(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 {
		return false
	}
	if _, ok := fields["type"]; !ok {
		return false
	}
	if _, ok := fields["key"]; !ok {
		return false
	}
	var entry authEntryJSON
	if json.Unmarshal(raw, &entry) != nil || entry.Type != authTypeAPIKey {
		return false
	}
	return entry.Key != ""
}

// seededProvider returns the seeded provider entry with id, or nil.
func (w *ConfigWriter) seededProvider(id string) *providerEntry {
	for i := range w.providers {
		if w.providers[i].ID == id {
			return &w.providers[i]
		}
	}
	return nil
}

// loadExistingMCP captures the on-disk mcpServers section (user-staged
// servers); re-emitted until a staged MCPServers source supersedes it.
// An unparseable file (or a non-object mcpServers value) sets mcpOK
// false — the same fail-closed leave-alone contract as corrupt
// auth.json/settings.json (round-2 review C5): a boot normalize must
// not delete user-staged MCP state the writer could not understand.
func (w *ConfigWriter) loadExistingMCP() {
	w.mcpOK = true
	data, err := os.ReadFile(w.mcpPath())
	if err != nil || len(data) == 0 {
		return
	}
	var doc struct {
		MCPServers json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(data, &doc) != nil || len(doc.MCPServers) == 0 {
		w.mcpOK = false
		return
	}
	var servers map[string]json.RawMessage
	if json.Unmarshal(doc.MCPServers, &servers) != nil {
		w.mcpOK = false
		return
	}
	w.mcpRaw = servers // nil (a JSON null) counts as parseable-empty
}

// loadExistingSettings captures settings.json minus the writer-owned
// defaultProvider/defaultModel keys, seeding the Model source from them
// when it is empty (opencode loadExisting parity: the boot model
// survives writer re-construction and later partial Applies). Corrupt
// file → settingsOK=false → renders leave the file alone (pi owns it).
func (w *ConfigWriter) loadExistingSettings() {
	data, err := os.ReadFile(w.settingsPath())
	if err != nil {
		w.settingsOK = true
		return
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(data, &settings) != nil {
		w.settingsOK = false
		return
	}
	w.settingsOK = true
	if w.model == "" {
		var provider, model string
		if raw, ok := settings["defaultProvider"]; ok {
			_ = json.Unmarshal(raw, &provider)
		}
		if raw, ok := settings["defaultModel"]; ok {
			_ = json.Unmarshal(raw, &model)
		}
		if provider != "" && model != "" {
			w.model = provider + "/" + model
			// Inherited, never claimed: this lifetime renders it under the
			// batch-atomicity carve-out (omit + marker on a rotated set) —
			// only an Apply(Model) claim verifies hard.
			w.modelFromDisk = true
		}
	}
	delete(settings, "defaultProvider")
	delete(settings, "defaultModel")
	w.settingsRaw = settings
}

// loadAdminPrompt reads the admin-configured system prompt file (path
// set via WithAdminPromptPath). Loaded once at construction; runtime
// updates ride the AdminPrompt Apply source. Silent on error — a missing
// file means no platform prompt, which is a valid state.
func (w *ConfigWriter) loadAdminPrompt() {
	if w.adminPromptPath == "" {
		return
	}
	data, err := os.ReadFile(w.adminPromptPath) //nolint:gosec // path from operator-controlled option
	if err != nil || len(data) == 0 {
		return
	}
	w.adminPrompt = string(data)
}

// --- rendering ----------------------------------------------------------

// modelsDoc is the models.json shape (models-configuration.md).
type modelsDoc struct {
	Schema    string                  `json:"$schema"`
	Providers map[string]providerJSON `json:"providers"`
}

type providerJSON struct {
	Name    string      `json:"name,omitempty"`
	BaseURL string      `json:"baseUrl,omitempty"`
	API     string      `json:"api,omitempty"`
	APIKey  string      `json:"apiKey,omitempty"`
	Models  []modelJSON `json:"models,omitempty"`
}

type modelJSON struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	ContextWindow int      `json:"contextWindow,omitempty"`
	MaxTokens     int      `json:"maxTokens,omitempty"`
	Input         []string `json:"input,omitempty"`
}

// authEntryJSON is auth.json's api-key credential shape (providers.md).
type authEntryJSON struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

// mcpDoc is the mcp.json shape (mcp.md). Entry field order follows the
// documented examples: stdio command/args/env, then url/headers, shared
// timeout last.
type mcpDoc struct {
	MCPServers map[string]mcpEntryJSON `json:"mcpServers"`
}

type mcpEntryJSON struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Timeout int               `json:"timeout,omitempty"`
}

// fileAction is what renderLocked should do with one config file.
type fileAction int

const (
	// fileLeave: pi owns the file and the writer does not understand it
	// (unparseable at construction) — never written, never removed.
	fileLeave fileAction = iota
	// fileRemove: the source renders nothing; an absent file is pi's
	// default state for every optional source.
	fileRemove
	// fileWrite: replace the file with the rendered bytes.
	fileWrite
)

// renderLocked re-renders every config file from the current sources.
// All bytes are built in memory first; writes happen afterwards so a
// build error touches nothing on disk. Each file is written atomically
// (temp + rename); see Apply for the failure window this leaves. The
// render manifest (Am. 3b) is written LAST — after every file write
// completes — so the manifest on disk always describes a render whose
// bytes fully landed; a restart mid-render leaves the previous
// manifest against a mixed file set, which the landed check reports
// as torn.
func (w *ConfigWriter) renderLocked() error {
	providerSet := w.renderedProvidersLocked()
	if err := w.verifyClaimedModelLocked(providerSet); err != nil {
		return err
	}

	modelJSONBytes, modelAct := w.buildModelsJSON(providerSet)
	authJSONBytes, authAct := w.buildAuthJSON(providerSet)
	mcpJSONBytes, mcpAct, err := w.buildMCPJSON()
	if err != nil {
		return err
	}
	settingsJSONBytes, settingsAct, err := w.buildSettingsJSON()
	if err != nil {
		return err
	}

	// #nosec G301 -- 0755 matches pi's own agent-dir default (the
	// runtime uid must traverse it); config files inside carry 0640/0660.
	// Flat mode only: the farm's writes land in the store's OWN target
	// dir (created by the store with 0750); the harness dir itself is
	// never a write coordinate when the farm is armed.
	if err := os.MkdirAll(w.dir, 0o755); err != nil { //nolint:gosec // G301 above; G703: w.dir is the constructor-fixed harness dir, never request-derived
		return fmt.Errorf("mkdir %s: %w", w.dir, err)
	}

	// The write plan pairs each file's action with its manifest
	// receipt, so the manifest and the writes cannot disagree. Names,
	// not paths: the store resolves the write coordinate (the
	// sidecar-owned target in farm mode — never the user-writable
	// harness path).
	plan := []struct {
		name   string
		data   []byte
		action fileAction
		perm   os.FileMode
	}{
		{"models.json", modelJSONBytes, modelAct, 0o640},
		{"auth.json", authJSONBytes, authAct, 0o660},
		{"mcp.json", mcpJSONBytes, mcpAct, 0o640},
		{"settings.json", settingsJSONBytes, settingsAct, 0o640},
	}
	receipts := make(map[string]string, len(piConfigFileNames))
	// Per-entry fail-soft (the 2026-12-13 incident doctrine): one
	// refused entry NEVER fails the whole render — the entry folds
	// into the typed conflict ledger, the receipt marks it, and every
	// other entry still lands (the App credential in auth.json must
	// not starve behind a settings.json it never needed).
	conflicted := false
	markerConflicted := false
	for _, f := range plan {
		if err := w.applyFile(f.name, f.data, f.action, f.perm); err != nil {
			var conflictErr *agent.ConfigApplyError
			if !errors.As(err, &conflictErr) {
				return err
			}
			conflicted = true
			receipts[f.name] = receiptConflict
			continue
		}
		receipts[f.name] = receiptFor(f.data, f.action)
	}
	promptApplied := false
	if err := w.writePromptFile(); err != nil {
		var conflictErr *agent.ConfigApplyError
		if !errors.As(err, &conflictErr) {
			return err
		}
		conflicted = true
	} else {
		promptApplied = true
	}
	if !promptApplied {
		receipts["APPEND_SYSTEM.md"] = receiptConflict
	} else if w.adminPrompt == "" {
		receipts["APPEND_SYSTEM.md"] = receiptAbsent
	} else {
		receipts["APPEND_SYSTEM.md"] = hashReceipt([]byte(w.adminPrompt))
	}
	if err := w.writeModelResolutionMarker(providerSet); err != nil {
		// The marker is platform-internal observability; a refused write
		// folds into the ledger like any entry (loud, retried) but must
		// not fail the render.
		var conflictErr *agent.ConfigApplyError
		if !errors.As(err, &conflictErr) {
			return err
		}
		markerConflicted = true
	}
	conflicted = conflicted || markerConflicted
	if err := w.writeRenderManifest(receipts); err != nil {
		return err
	}
	if conflicted {
		return &agent.ConfigApplyError{Conflicts: w.store.Conflicts()}
	}
	return nil
}

// verifyClaimedModelLocked is the no-silent-fallback contract
// (tsk-cloven-loggia-thirsts): a model source CLAIMED by this writer
// lifetime (Apply with a non-nil Model — never inherited from disk)
// that does not resolve against the rendered provider set FAILS the
// render with agent.UnresolvedModelError naming the id and the
// available catalog. An inherited (disk-seeded) source is the
// batch-atomicity carve-out: it renders on (the provider batch must
// land; a hard error here wedges the boot before the model leg can
// re-claim) and degrades LOUDLY elsewhere — buildSettingsJSON omits
// the default keys, the model-resolution marker records the failed
// selection, ModelSourceRouted reports the id. Claims never degrade:
// they fail, and the Apply rolls back untouched.
func (w *ConfigWriter) verifyClaimedModelLocked(providerSet []providerEntry) error {
	if w.model == "" || w.modelFromDisk {
		return nil // no claim to verify (empty or inherited)
	}
	if _, _, ok := w.resolveModelLocked(providerSet); ok {
		return nil
	}
	return &agent.UnresolvedModelError{
		Model:     w.model,
		Available: availableCatalog(providerSet),
	}
}

// availableCatalog renders the provider/model set the render carries —
// the "available" half of the unresolved-model error, so the operator
// sees what IS servable next to the id that is not. Deterministic
// (sorted providers, sorted models); a first-party provider without a
// declared list renders as "<id>/<catalog-sourced>" (pi's own catalog
// supplies the models — config-side verification cannot enumerate
// them).
func availableCatalog(providerSet []providerEntry) []string {
	out := make([]string, 0, len(providerSet))
	for _, p := range providerSet {
		if len(p.Models) == 0 {
			out = append(out, p.ID+"/<catalog-sourced>")
			continue
		}
		for _, m := range p.Models {
			out = append(out, p.ID+"/"+m.ID)
		}
	}
	return out
}

// receiptFor derives one file's manifest receipt from its render plan.
func receiptFor(data []byte, action fileAction) string {
	switch action {
	case fileLeave:
		return receiptUnmanaged
	case fileRemove:
		return receiptAbsent
	default:
		return hashReceipt(data)
	}
}

// hashReceipt is the sha256 digest of rendered bytes, hex-encoded.
func hashReceipt(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// landedReadFile is ConfigLandedWhereRead's per-file read (a seam: the
// unprivileged protected_symlinks emulation pin refuses reads through a
// harness link the way the kernel refuses the uid-2000 sidecar; the
// root-gated pin proves the real kernel rule).
var landedReadFile = os.ReadFile

// renderManifestDoc is the on-disk manifest shape (renderManifestFile).
type renderManifestDoc struct {
	Files map[string]string `json:"files"`
}

// writeRenderManifest records the completed render's receipts. The
// write is atomic (temp + rename); a failure fails the render — the
// writer cannot certify a manifest it did not persist.
func (w *ConfigWriter) writeRenderManifest(receipts map[string]string) error {
	if w.dir == "" {
		return nil
	}
	b, err := json.MarshalIndent(renderManifestDoc{Files: receipts}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal render manifest: %w", err)
	}
	return atomicWrite(w.manifestPath(), b, 0o640)
}

// ConfigLandedWhereRead implements agent.ConfigLandedReporter (Am. 3b):
// every file of the last completed render must be on disk
// byte-identical. Read-only; takes the writer lock so a concurrent
// Apply cannot interleave file writes into one check (statusz renders
// this per poll).
func (w *ConfigWriter) ConfigLandedWhereRead() agent.ConfigLandedState {
	w.mu.Lock()
	defer w.mu.Unlock()

	state := agent.ConfigLandedState{Location: w.dir}
	data, err := os.ReadFile(w.manifestPath()) //nolint:gosec // G703: the store's own internal manifest coordinate (fixed name under the store-owned dir)
	if err != nil {
		state.Reason = "render manifest absent — no completed render to certify"
		return state
	}
	var manifest renderManifestDoc
	if json.Unmarshal(data, &manifest) != nil || manifest.Files == nil {
		state.Reason = "render manifest unreadable"
		return state
	}
	for name, receipt := range manifest.Files {
		if receipt == receiptUnmanaged {
			continue // pi-owned file: the render never wrote it; not ours to certify
		}
		// Never read through the harness link (tsk-scenic-factory-loses):
		// the uid-2000 sidecar is refused the follow by
		// fs.protected_symlinks (uid-1000 link, world-writable sticky
		// /pi-agent), which read every file "torn" while each target
		// matched its receipt. "Where read" is the link's shape (Lstat,
		// never followed) plus the target's bytes.
		path := w.store.ReadPath(name)
		intact, present := w.store.LinkIntact(name)
		if receipt == receiptAbsent {
			if _, statErr := os.Lstat(path); statErr == nil || (present && !intact) { //nolint:gosec // G703: name is a key of our own render manifest under the store-owned target dir
				state.Torn = append(state.Torn, name)
			}
			continue
		}
		if !intact {
			state.Torn = append(state.Torn, name)
			continue
		}
		onDisk, readErr := landedReadFile(path)
		if readErr != nil || hashReceipt(onDisk) != receipt {
			state.Torn = append(state.Torn, name)
		}
	}
	sort.Strings(state.Torn)
	state.Landed = len(state.Torn) == 0
	return state
}

// ConfigApplyConflicts implements agent.ConfigConflictReporter: the
// current typed conflict ledger off the delivery store — the ensure
// pass's records (a foreign file at a link path, a refused quarantine)
// plus the last apply's per-entry records. healthz renders the
// warning lines and the structured field the controller mirrors into
// the Workspace's SecretsDelivery surface; silence here on a live
// conflict is the pre-fix behavior and is pinned red. Read-only and
// safe for concurrent use (the store's own lock; never the writer's
// render lock).
func (w *ConfigWriter) ConfigApplyConflicts() []agent.ConfigFileConflict {
	return w.store.Conflicts()
}

// EnsureConfigDelivery implements agent.ConfigDeliveryEnsurer: the
// (idempotent) link-farm pass — every managed harness path must be a
// symlink to our sidecar-owned target, a pre-existing real file there
// is quarantined (escalating cross-uid) and replaced, and every
// unresolved case returns as a typed, surfaced conflict. Boot calls
// it once before the first Apply; the batch pipeline calls it before
// every Apply so a boot-time conflict — the uid-1000 supervisor side
// is not up yet when the sidecar boots — converges on the first
// resync instead of persisting until the next container restart.
// Flat mode (no target dir) is a no-op returning nil.
func (w *ConfigWriter) EnsureConfigDelivery() []agent.ConfigFileConflict {
	return w.store.Ensure()
}

// Compile-time optional-observability assertions (#2192 Am. 10): the
// writer exposes the models leg's surface; drift breaks HERE.
var _ agent.ModelSourceReporter = (*ConfigWriter)(nil)

// ModelSourceRouted is the models seam's pod-side observability
// surface (#2192, epic #2164 Am. 10 — the statusz seam-routing block's
// models:routed leg): whether the platform's model source ROUTED into
// the harness's model read — the default provider/model the render
// resolves against the rendered provider set, landing in settings.json
// (children read it at spawn). The failure it names is the #2164
// incident class: an opencode-shaped boot write leaves the pi agent
// dir without a resolvable model, `get_state` reports model:unknown,
// and every turn spawns model-blind. Read-only, mutex-guarded like
// every writer surface; never an I/O probe.
func (w *ConfigWriter) ModelSourceRouted() agent.ModelSourceState {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.model == "" {
		return agent.ModelSourceState{
			Reason: "no model source (the boot chain's model leg never landed — settings.json carries no default)",
		}
	}
	provider, modelID, ok := w.resolveModelLocked(w.renderedProvidersLocked())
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

// renderedProvidersLocked is the ordered provider list models.json (and
// model resolution) render from: source providers plus the relay entry
// (when applied with a URL). First-party source entries (no BaseURL)
// render an allowlist-only models.json entry when they declare models;
// custom endpoints render full entries.
func (w *ConfigWriter) renderedProvidersLocked() []providerEntry {
	out := make([]providerEntry, 0, len(w.providers)+1)
	out = append(out, w.providers...)
	if w.relay != nil && w.relay.URL != "" {
		models := make([]providerSourceModel, 0, len(w.relay.Models))
		for _, m := range w.relay.Models {
			models = append(models, providerSourceModel{
				ID: m.ID, Name: m.Name, Context: m.ContextLimit, Output: m.OutputLimit,
			})
		}
		out = append(out, providerEntry{
			ID:      relayProviderID,
			BaseURL: w.relay.URL,
			APIKey:  w.relayAPIKey,
			API:     openaiCompletionsAPI,
			Models:  models, // non-nil even when empty: the relay claims exactly its model list
		})
	}
	sortProviders(out)
	return out
}

// buildModelsJSON renders models.json. Returns fileRemove when no
// provider would be rendered — an absent models.json is pi's default
// state, so the file is removed instead of emptied.
func (w *ConfigWriter) buildModelsJSON(providerSet []providerEntry) ([]byte, fileAction) {
	providers := make(map[string]providerJSON, len(providerSet))
	for _, p := range providerSet {
		entry := providerJSON{API: p.API, APIKey: p.APIKey, BaseURL: p.BaseURL}
		if entry.API == "" && p.BaseURL != "" {
			// Custom endpoint without a declared protocol: the platform's
			// formatter shapes all custom endpoints OpenAI-compatible (the
			// opencode npm "@ai-sdk/openai-compatible" ⇔ baseURL pairing).
			// A pi-native declared api (e.g. anthropic-messages) wins.
			entry.API = openaiCompletionsAPI
		}
		for _, m := range p.Models {
			mj := modelJSON{ID: m.ID, Name: m.Name, ContextWindow: m.Context, MaxTokens: m.Output}
			if m.ImageInput {
				mj.Input = []string{"text", "image"}
			}
			entry.Models = append(entry.Models, mj)
		}
		if p.BaseURL == "" {
			// First-party provider: the credential rides auth.json (the
			// auth.json-keyed restart contract), so models.json carries
			// at most the declared model additions — and nothing at all
			// when no list is declared (pi's catalog supplies those).
			entry.APIKey = ""
			if len(entry.Models) == 0 {
				continue
			}
		}
		providers[p.ID] = entry
	}
	if len(providers) == 0 {
		return nil, fileRemove
	}
	doc := modelsDoc{Schema: modelsSchemaURL, Providers: providers}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fileLeave // unreachable: the shape is marshal-safe
	}
	return b, fileWrite
}

// buildAuthJSON renders auth.json: first-party provider credentials
// (type api_key) over the preserved non-writer-owned extras. fileLeave
// when the on-disk file is pi-owned garbage; fileRemove when the render
// is empty (the file could only contain writer-rendered output —
// construction captured everything else into extras).
func (w *ConfigWriter) buildAuthJSON(providerSet []providerEntry) ([]byte, fileAction) {
	if !w.authExtrasOK {
		return nil, fileLeave // pi-owned unparseable file: leave alone
	}
	// extras are raw JSON captured at construction — re-emit verbatim
	// rather than re-typing them (OAuth entries carry fields the api_key
	// struct does not model).
	out := make(map[string]json.RawMessage, len(w.authExtra)+len(providerSet))
	for k, v := range w.authExtra {
		out[k] = v
	}
	for _, p := range providerSet {
		if p.BaseURL != "" {
			continue // custom endpoint: credential rides models.json apiKey
		}
		if p.APIKey == "" {
			continue
		}
		entry, err := json.Marshal(authEntryJSON{Type: authTypeAPIKey, Key: p.APIKey})
		if err != nil {
			continue
		}
		out[p.ID] = entry
	}
	if len(out) == 0 {
		return nil, fileRemove
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, fileLeave // unreachable: raw-message map is marshal-safe
	}
	return b, fileWrite
}

// buildMCPJSON renders mcp.json: staged servers are authoritative; with
// no staged source the section captured at construction is re-emitted.
// The platform's built-in entry (WithPlatformMCPEntry) is stamped over
// BOTH branches — the pre-marshal-hook parity: no staged clear or raw
// re-emit can drop it. fileLeave when the on-disk file was unparseable
// (pi/user-owned — never clobbered); fileRemove when nothing is left
// to declare (and no platform entry is pinned).
func (w *ConfigWriter) buildMCPJSON() ([]byte, fileAction, error) {
	if !w.mcpOK {
		return nil, fileLeave, nil
	}
	hasPlatform := w.platformMCP.Name != ""
	if len(w.mcpServers) > 0 {
		servers := make(map[string]mcpEntryJSON, len(w.mcpServers)+1)
		for _, srv := range w.mcpServers {
			servers[srv.Name] = renderMCPServerEntry(srv)
		}
		if hasPlatform {
			servers[w.platformMCP.Name] = renderMCPServerEntry(w.platformMCP)
		}
		b, err := json.MarshalIndent(mcpDoc{MCPServers: servers}, "", "  ")
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal mcp.json: %w", err)
		}
		return b, fileWrite, nil
	}
	if len(w.mcpRaw) == 0 && !hasPlatform {
		return nil, fileRemove, nil
	}
	servers := make(map[string]json.RawMessage, len(w.mcpRaw)+1)
	for k, v := range w.mcpRaw {
		servers[k] = v
	}
	if hasPlatform {
		entry, err := json.Marshal(renderMCPServerEntry(w.platformMCP))
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal platform mcp entry: %w", err)
		}
		servers[w.platformMCP.Name] = entry
	}
	b, err := json.MarshalIndent(mcpDocRaw{MCPServers: servers}, "", "  ")
	if err != nil {
		return nil, fileLeave, fmt.Errorf("marshal mcp.json: %w", err)
	}
	return b, fileWrite, nil
}

// mcpDocRaw re-emits the captured on-disk section verbatim.
type mcpDocRaw struct {
	MCPServers map[string]json.RawMessage `json:"mcpServers"`
}

// renderMCPServerEntry converts one agent.MCPServerEntry to pi's
// mcpServers shape. Remote transports (http, sse) render as URL entries
// — pi has no SSE transport ("The legacy SSE transport is not
// supported", mcp.md) and skips invalid entries itself, so an sse URL is
// rendered as-is and reported by `pi mcp list` rather than silently
// dropped here. stdio renders as command/args/env. TimeoutMs converts
// to pi's integer-seconds timeout (ceil; a sub-second value keeps 1s).
func renderMCPServerEntry(srv agent.MCPServerEntry) mcpEntryJSON {
	entry := mcpEntryJSON{}
	if srv.Transport == "http" || srv.Transport == "sse" {
		entry.URL = srv.URL
		if len(srv.Headers) > 0 {
			entry.Headers = srv.Headers
		}
	} else {
		entry.Command = srv.Command
		if len(srv.Args) > 0 {
			entry.Args = srv.Args
		}
		if len(srv.Env) > 0 {
			entry.Env = srv.Env
		}
	}
	if srv.TimeoutMs > 0 {
		entry.Timeout = (srv.TimeoutMs + 999) / 1000
	}
	return entry
}

// buildSettingsJSON renders settings.json: the captured settings (minus
// writer-owned keys) plus the resolved defaultProvider/defaultModel and
// the platform's web-access default (#2464).
//
// Model resolution parity: a CLAIMED unresolvable selection never
// reaches this builder (renderLocked's verifyClaimedModelLocked fails
// the render first — tsk-cloven-loggia-thirsts). What CAN arrive
// unresolved is an INHERITED (disk-seeded) source under the
// batch-atomicity carve-out: the default keys are omitted (a bare or
// stale id poisons pi's startup model exactly as it poisoned
// opencode's — incident 2026-08-16) and land in the warning marker
// instead; pi then applies its own default and the selection self-heals
// on a render where the provider exists again. The degradation is
// surfaced by the marker (healthz), ModelSourceRouted (statusz) and the
// spawn pre-flight gate — never silently.
//
// The web-access default (#2464): the render fills `packages` (the
// pi-web-access declaration — pi v1.8.0 ships no built-in web tools;
// the capability rides pi's package mechanism) and `defaultTools`
// (+web_search/+fetch_content, pi's "+name adds a tool" vocabulary) so
// a fresh pi session searches and fetches out of the box — the opencode
// leg's websearch parity (opencode exposes /api/websearch natively in
// the pinned harness's own API; pi's harness-native route to the same
// user-visible capability is its package ecosystem, so the parity rides
// the `packages` declaration instead of a harness flag). The fill is
// FILL-ONLY-WHAT-THE-USER-HASN'T-SET (the #2348 hand-written-settings
// contract): a key present in the captured settings — the user's hand-
// written packages list or defaultTools selection — survives VERBATIM
// and owns the key (the platform never merges into or clobbers it; a
// user's own `pi install` therefore wins, and the platform's fill is
// sticky-once: it lands on fresh agent dirs and dirs that never carried
// the key, and never overrides a later hand-write). Neither default is
// an Apply source and neither carries state between renders, so neither
// contributes to restartRequired (the static default is identical on
// every render). The constants' pin/capability notes live above them.
func (w *ConfigWriter) buildSettingsJSON() ([]byte, fileAction, error) {
	if !w.settingsOK {
		return nil, fileLeave, nil // pi-owned unparseable file: leave alone
	}
	settings := make(map[string]json.RawMessage, len(w.settingsRaw)+4)
	for k, v := range w.settingsRaw {
		settings[k] = v
	}
	delete(settings, "defaultProvider")
	delete(settings, "defaultModel")
	providerSet := w.renderedProvidersLocked()
	if provider, modelID, ok := w.resolveModelLocked(providerSet); ok {
		pJSON, err := json.Marshal(provider)
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal defaultProvider: %w", err)
		}
		mJSON, err := json.Marshal(modelID)
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal defaultModel: %w", err)
		}
		settings["defaultProvider"] = pJSON
		settings["defaultModel"] = mJSON
	}
	// #2464: fill-only-what-the-user-hasn't-set (see the doc comment) —
	// a captured key survives; only an ABSENT key gets the platform
	// default. Always-on keys (a fresh agent dir renders both even with
	// no Apply source at all), so settings.json is never emptied by the
	// defaults' presence.
	if _, ok := settings["packages"]; !ok {
		pJSON, err := json.Marshal([]string{webAccessPackageSpec})
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal packages default: %w", err)
		}
		settings["packages"] = pJSON
	}
	if _, ok := settings["defaultTools"]; !ok {
		tJSON, err := json.Marshal(webAccessDefaultTools)
		if err != nil {
			return nil, fileLeave, fmt.Errorf("marshal defaultTools default: %w", err)
		}
		settings["defaultTools"] = tJSON
	}
	if len(w.platformSkills) > 0 {
		var skills []string
		raw, has := settings["skills"]
		if !has || json.Unmarshal(raw, &skills) == nil {
			sJSON, err := json.Marshal(mergeSkillPaths(skills, w.platformSkills))
			if err != nil {
				return nil, fileLeave, fmt.Errorf("marshal skills: %w", err)
			}
			settings["skills"] = sJSON
		}
	}
	if len(settings) == 0 {
		// Nothing writer-owned and nothing captured: an absent file is
		// pi's default state. (Unreachable with the #2464 defaults in
		// place — they always populate the render — but the guard stays
		// for the fileLeave shape and future key removals.)
		return nil, fileRemove, nil
	}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, fileLeave, fmt.Errorf("marshal settings.json: %w", err)
	}
	return b, fileWrite, nil
}

// mergeSkillPaths appends each platform path not already listed.
func mergeSkillPaths(have, platform []string) []string {
	out := append([]string{}, have...)
	for _, p := range platform {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// resolveModelLocked qualifies and verifies the model source against the
// rendered provider set — the pi equivalent of the opencode pipeline's
// resolveModelWithProvider (cmd/workspace-agentd/secrets.go), run inside
// the writer because pi has no external boot resolver.
//
//	qualified "prov/model": prov must exist; an allowlisted provider must
//	  CLAIM the model (a first-party provider without a declared list
//	  cannot be verified config-side — existence stands).
//	flat "model": the first provider (sorted by id, deterministic)
//	  whose allowlist claims it qualifies it.
//
// Split on the FIRST "/" (a bare id parses as provider + empty tail and
// is rejected — the incident's own parse shape).
func (w *ConfigWriter) resolveModelLocked(providerSet []providerEntry) (provider, modelID string, ok bool) {
	if w.model == "" {
		return "", "", false
	}
	if idx := strings.Index(w.model, "/"); idx > 0 && idx < len(w.model)-1 {
		wantProv, wantModel := w.model[:idx], w.model[idx+1:]
		for _, p := range providerSet {
			if p.ID != wantProv {
				continue
			}
			if len(p.Models) == 0 {
				return wantProv, wantModel, true
			}
			for _, m := range p.Models {
				if m.ID == wantModel {
					return wantProv, wantModel, true
				}
			}
		}
		return "", "", false
	}
	// Flat: scan the allowlisted providers (sorted) for a claim.
	for _, p := range providerSet {
		for _, m := range p.Models {
			if m.ID == w.model {
				return p.ID, m.ID, true
			}
		}
	}
	return "", "", false
}

// writePromptFile renders APPEND_SYSTEM.md (never SYSTEM.md — see the
// package comment). Empty source removes the file: absence is pi's
// no-append default, and a stale file would keep injecting a cleared
// prompt. Routed through the store: the entry write carries the
// per-entry fail-soft + conflict discipline (a quarantined prompt
// file converges; a refused write is a typed conflict, never a
// whole-render failure).
func (w *ConfigWriter) writePromptFile() error {
	if w.adminPrompt == "" {
		return w.store.RemoveEntry("APPEND_SYSTEM.md")
	}
	return w.store.WriteEntry("APPEND_SYSTEM.md", []byte(w.adminPrompt), 0o640)
}

// writeModelResolutionMarker maintains the unresolvable-model marker
// inside the agent dir (warnPath's default): written when the model
// source is set but unresolvable against this render's provider set;
// removed when the selection resolves or no selection exists
// (stale-marker hygiene, applyWorkspaceConfig parity). When the
// marker's coordinate is the in-dir default it rides the store's
// managed set (a farm link + the conflict discipline); an overridden
// path is outside the farm and stays a direct write.
func (w *ConfigWriter) writeModelResolutionMarker(providerSet []providerEntry) error {
	path := w.warnPath()
	if path == "" {
		return nil
	}
	inDir := path == w.store.HarnessPath(modelResolutionWarningFile)
	if w.model == "" {
		// No model source: the marker is removed ONLY on an explicit
		// clear claim this lifetime — the one no-source state that is
		// evidence the failed selection no longer applies. Any other
		// no-source state is NOT evidence of heal: absence of a source is
		// not evidence the failed selection healed — the marker IS the
		// record of the failed selection. Erasing it here would make the
		// fresh-pod failed-claim shape read healthy at healthz and pass
		// the spawn pre-flight's marker leg: the materialize chain's
		// applyModel error path writes the marker for a refused workspace
		// default, and the boot stamp's NEW writer lifetime (empty Apply,
		// no model source anywhere) must not un-write it (review round 0,
		// pi-bootstamp-clears-failedclaim-marker). The materialize chain
		// owns the deliberate removals (applyModel success, and
		// applyFallbackModel when nothing is substituted).
		if !w.modelCleared {
			return nil
		}
		if inDir {
			return w.store.RemoveEntry(modelResolutionWarningFile)
		}
		return removeIfExists(path)
	}
	if _, _, ok := w.resolveModelLocked(providerSet); ok {
		if inDir {
			return w.store.RemoveEntry(modelResolutionWarningFile)
		}
		return removeIfExists(path)
	}
	payload, err := json.Marshal(struct {
		DefaultModel string `json:"defaultModel"`
	}{DefaultModel: w.model})
	if err != nil {
		return nil // non-fatal: only the user-visible warning is lost
	}
	if inDir {
		return w.store.WriteEntry(modelResolutionWarningFile, payload, 0o640)
	}
	return atomicWrite(path, payload, 0o640)
}

// --- path helpers -------------------------------------------------------

// The loadExisting read paths go through the store's ReadPath: the
// TARGET side in farm mode (a uid that cannot follow the link —
// fs.protected_symlinks: a foreign-owned link in the world-writable
// sticky agent dir — still seeds its sources correctly), the harness
// path in flat mode as always. Writes never touch these accessors
// (renderLocked routes through the store's write coordinate).
func (w *ConfigWriter) modelsPath() string       { return w.store.ReadPath("models.json") }
func (w *ConfigWriter) authPath() string         { return w.store.ReadPath("auth.json") }
func (w *ConfigWriter) mcpPath() string          { return w.store.ReadPath("mcp.json") }
func (w *ConfigWriter) settingsPath() string     { return w.store.ReadPath("settings.json") }
func (w *ConfigWriter) appendSystemPath() string { return w.store.ReadPath("APPEND_SYSTEM.md") }
func (w *ConfigWriter) manifestPath() string     { return w.store.InternalPath(renderManifestFile) }
func (w *ConfigWriter) warnPath() string {
	if w.warnPathOverride != "" {
		return w.warnPathOverride
	}
	if w.dir == "" {
		return ""
	}
	return filepath.Join(w.dir, modelResolutionWarningFile)
}

// applyFile enacts one fileAction on the named entry, routed through
// the delivery store: fileWrite atomically replaces the TARGET with
// bytes at perm; fileRemove removes the target (absence is the
// delete); fileLeave touches nothing. The store owns the write
// coordinate (sidecar-owned target in farm mode — the user-writable
// harness path is never an Apply write coordinate) and the per-entry
// conflict discipline (typed conflict + escalation + one retry,
// never a whole-render failure).
func (w *ConfigWriter) applyFile(name string, data []byte, action fileAction, perm os.FileMode) error {
	switch action {
	case fileLeave:
		return nil
	case fileRemove:
		return w.store.RemoveEntry(name)
	default:
		return w.store.WriteEntry(name, data, perm)
	}
}

func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) { //nolint:gosec // G703: callers pass render-manifest coordinates under the writer's own dirs
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}

// atomicWrite writes data to a temp file in path's directory, then
// renames it into place. Delegates to the shared discipline
// (configdelivery.AtomicWrite — one write helper across both harness
// writers, same-dir temp + rename, same error shapes) for the two
// direct-write sites that ride the store's coordinates without the
// per-entry conflict machinery (the render manifest and an
// overridden warn path): a failure there is a render failure, not a
// quarantine candidate.
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	return configdelivery.AtomicWrite(path, data, perm)
}

// --- providers source conversion -----------------------------------------

// providersFromAgentEntries converts the seam's agent-neutral
// ProviderEntry values into the writer's provider entries. This is THE
// seam boundary (#2193): the pi writer consumes typed entries and
// renders its own files — it never parses another arm's formatter
// output (the ~150-line opencode-shape parse, incl. the speculative
// pi-native probe, is gone with the Formatted bytes it consumed).
//
// The entry Default is IGNORED — the Model source is owned by its own
// Apply field (opencode SetProviders parity). API stays empty: a
// declared api discriminator is pi-owned state (models.json on disk,
// loadExistingModels); platform entries carry none, so the
// BaseURL⇒openai-completions default applies in buildModelsJSON.
//
// Limit pairs render PER-FIELD (pi-native semantics, pinned by
// TestApply_ProviderEntries_HalfLimitPair): ContextLimit and
// OutputLimit are independent declarations at the seam, and models.json
// carries each under its own omitempty (modelJSON) — a half-declared
// pair renders exactly the declared key. This matches the Relay
// source's per-field conversion (renderedProvidersLocked) and is a
// DELIBERATE departure from the demolished pipeline, whose
// formatter→parse round-trip dropped half pairs: both-or-omit is
// opencode's own format constraint (its "limit" block requires context
// and output together) and must not leak into this arm.
func providersFromAgentEntries(in []agent.ProviderEntry) []providerEntry {
	if len(in) == 0 {
		return nil
	}
	entries := make([]providerEntry, 0, len(in))
	for _, e := range in {
		// The relay id is owned exclusively by the Relay source — an
		// entry carrying it would collide with the relay entry
		// rendered from that source.
		if isRelayID(e.ID) {
			continue
		}
		entry := providerEntry{ID: e.ID, BaseURL: e.BaseURL, APIKey: e.APIKey}
		if len(e.Models) > 0 {
			entry.Models = make([]providerSourceModel, 0, len(e.Models))
			for _, m := range e.Models {
				pm := providerSourceModel{ID: m.ID, Name: m.Name, Context: m.ContextLimit, Output: m.OutputLimit}
				if m.Attachment != nil && *m.Attachment {
					pm.ImageInput = true
				}
				entry.Models = append(entry.Models, pm)
			}
		}
		entries = append(entries, entry)
	}
	// Deterministic provider and model order (golden renders must be
	// stable; the callers' slice order is not canonical).
	sortProviders(entries)
	if len(entries) == 0 {
		return nil
	}
	return entries
}

// isRelayID reports whether id is the relay provider id — owned
// exclusively by the Relay source.
func isRelayID(id string) bool { return id == relayProviderID }

func sortProviders(entries []providerEntry) {
	sort.Slice(entries, func(i, j int) bool { return entries[i].ID < entries[j].ID })
	for _, e := range entries {
		sortModels(e.Models)
	}
}

func sortModels(models []providerSourceModel) {
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
}

// EnsureSupervisorLinkFarm runs the LINKS-ONLY farm pass for a pi
// agent dir (#2348, the 0.44.47 models incident's follow-through):
// the supervisor (uid 1000 — the harness's own uid) owns the links in
// the world-writable sticky agent dir, because fs.protected_symlinks
// allows exactly the dir owner and the link's owner to follow a
// symlink there — a uid-2000-created link is permanently unreadable
// for the harness. The pass manages the writer's whole file surface
// (the five pi-read files + the in-dir model-resolution marker, the
// NewConfigWriter default) and creates/replaces the links as THIS
// process's uid. It never writes targets (the sidecar's render is the
// only writer — the 0750 target dir's integrity property) and never
// applies config: the caller discards the writer.
func EnsureSupervisorLinkFarm(store *configdelivery.Store) []agent.ConfigFileConflict {
	store.Manage(piConfigFileNames[:]...)
	store.Manage(modelResolutionWarningFile)
	return store.Ensure()
}
