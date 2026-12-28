// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/testguard"
)

// bootstrapResponse is the JSON envelope returned by POST /internal/v1/pod-bootstrap.
// Secrets is the decrypted credential array (same shape as secrets.json);
// WorkspaceConfig carries the default-model selection read from PostgreSQL
// (F1 — previously delivered via the K8s Secret's workspace-config.json key);
// AdminPrompt is the merged platform→org→role→user system prompt;
// AllowedExternalDirectories is the instance setting that the AgentConfigWriter
// merges into the TOP-LEVEL permission.external_directory (the LIVE key on
// pinned opencode — mode.permissions is inert) as "allow" rules (stops
// agents prompting for /tmp/* on every session).
type bootstrapResponse struct {
	Secrets                    json.RawMessage `json:"secrets"`
	WorkspaceConfig            json.RawMessage `json:"workspaceConfig,omitempty"`
	AdminPrompt                string          `json:"adminPrompt,omitempty"`
	AllowedExternalDirectories []string        `json:"allowedExternalDirectories,omitempty"`
	// AgentRoles is the workspace's addressable agent-role vocabulary
	// (a types.MaterializedAgentRole JSON array) written VERBATIM to
	// agentd.AgentRolesPath — the ConfigWriter materializes each entry
	// as a named opencode agent so stage-persona dispatches resolve
	// (the A8 seam). RawMessage on purpose: the pod never interprets
	// the vocabulary, it stages it.
	AgentRoles json.RawMessage `json:"agentRoles,omitempty"`
}

// bootstrapRequest is the JSON body POSTed to the API. ContractVersion
// 2 negotiates the revisioned envelope + conditional 304s
// (US-70.2); ClientManifestHash presents the prior envelope's manifest
// hash when one exists (empty on first boot / legacy prior file).
type bootstrapRequest struct {
	WorkspaceID        string `json:"workspaceID"`
	ContractVersion    int    `json:"contractVersion,omitempty"`
	ClientManifestHash string `json:"clientManifestHash,omitempty"`
}

// bootstrapContractV2 is the delivery contract this client speaks.
const bootstrapContractV2 = 2

// First-boot fetch retry bounds (#1300): transient CNI/service warming
// ("no route to host" to the API ClusterIP) outlives a single attempt
// but is measured in seconds — 3 attempts with linear backoff (2s, 4s)
// adds ≤6s of boot latency in the worst case while absorbing the
// transient. A 401 is never retried (token rejection does not heal in
// seconds) and a last-good batch skips the retry entirely.
const (
	bootstrapFetchAttempts     = 3
	bootstrapFetchRetryBackoff = 2 * time.Second
)

// errBootstrapUnauthorized marks a pull the API answered with 401 —
// the projected SA token was rejected (expired beyond the kubelet's
// rotation, or audience mismatch). Callers distinguish it to surface
// pull_unauthorized instead of the generic pull_failed.
var errBootstrapUnauthorized = errors.New("bootstrap: API returned 401")

// runBootstrapCommand implements the `workspace-agentd bootstrap` subcommand.
// It fetches decrypted secrets from the API using a projected ServiceAccount
// token and writes them to /sandbox-cfg/secrets.json (+ workspace-config.json).
//
// The subcommand NEVER blocks pod boot: on any failure (network error, API
// down, malformed response, missing token) it writes an empty secrets array
// and exits 0. The resync notify-pull path handles
// credential delivery on the user's first activation — identical to the
// behavior when a workspace has no credential bindings.
//
// Exit codes: 0 always (even on failure — graceful degradation), except 2
// for flag-parse errors or missing required --workspace-id.
func runBootstrapCommand(args []string, _ io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	fs.SetOutput(stderr)

	workspaceID := fs.String("workspace-id", "", "workspace ID to fetch secrets for (required)")
	apiURL := fs.String("api-url", os.Getenv("LLMSAFESPACE_API_URL"), "API service base URL")
	tokenFile := fs.String("token-file", bootstrapTokenPath, "projected SA token file")
	out := fs.String("out", "/sandbox-cfg/secrets.json", "output secrets.json path")
	// adminPromptOut is the file the bootstrap subcommand writes the merged
	// platform→org→role→user system prompt to, if the API returns a non-empty
	// AdminPrompt. Defaults to agentd.AdminPromptPath (/sandbox-runtime/admin-prompt.md).
	// Symmetric with --out; exposed as a flag so tests can write to a
	// t.TempDir() rather than the production tmpfs path.
	adminPromptOut := fs.String("admin-prompt-out", agentd.AdminPromptPath, "output admin-prompt.md path")
	// allowedDirsOut is the file the bootstrap subcommand writes the instance's
	// allowedExternalDirectories setting to (as a JSON array of glob patterns),
	// if the API returns a non-empty list. The AgentConfigWriter reads it via
	// loadAllowedDirs and merges each pattern into the LIVE top-level
	// permission.external_directory as an "allow" rule. Defaults to
	// agentd.AllowedDirsPath. Symmetric with
	// --admin-prompt-out; exposed as a flag so tests can target a t.TempDir().
	allowedDirsOut := fs.String("allowed-dirs-out", agentd.AllowedDirsPath, "output allowed-dirs.json path")
	// agentRolesOut is the file the bootstrap subcommand writes the
	// workspace's agent-role vocabulary to (VERBATIM — a JSON array of
	// types.MaterializedAgentRole), if the API returns a non-empty
	// list. The AgentConfigWriter reads it via loadAgentRoles and
	// materializes each role as a named opencode agent (agent.<roleID>)
	// — the resolution seam for board stage-persona dispatches
	// (spec["agent"] = <roleId>; NODE-EXECUTE-CONTRACT §A8). Defaults
	// to agentd.AgentRolesPath. Symmetric with --admin-prompt-out;
	// exposed as a flag so tests can target a t.TempDir().
	agentRolesOut := fs.String("agent-roles-out", agentd.AgentRolesPath, "output agent-roles.json path")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *workspaceID == "" {
		_, _ = fmt.Fprintln(stderr, "bootstrap: --workspace-id is required")
		return 2
	}

	if err := os.MkdirAll(filepath.Dir(*out), 0o750); err != nil {
		_, _ = fmt.Fprintf(stderr, "bootstrap: failed to create output dir: %v\n", err)
		writeEmptySecrets(*out, stderr)
		return 0
	}

	priorHash, hasPriorBatch := readPriorBatch(*out)

	token, err := os.ReadFile(*tokenFile)
	if err != nil {
		if hasPriorBatch {
			_, _ = fmt.Fprintf(stderr, "bootstrap: token file unreadable (%s): %v; keeping last-good batch at %s\n", *tokenFile, err, *out)
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "bootstrap: token file unreadable (%s): %v\n", *tokenFile, err)
		writeEmptySecrets(*out, stderr)
		return 0
	}

	// #1300: a first-boot fetch failure degrades to an EMPTY batch —
	// which boots opencode with no providers and (with the registry
	// frozen at boot state) can wedge the workspace's models until a
	// restart. The observed first-boot failure mode ("no route to
	// host" to the API ClusterIP) is transient CNI/service warming
	// measured in seconds, so a short bounded retry absorbs it without
	// meaningfully delaying boot. Last-good batches are NOT retried
	// (the resync path heals those; instant boot preferred).
	var secrets json.RawMessage
	var notModified bool
	var wsCfg json.RawMessage
	var adminPrompt string
	var allowedDirs []string
	var agentRoles json.RawMessage
	var fetchErr error
	// attempts is the number of pulls actually made: bootstrapFetchAttempts
	// on a failing first boot, exactly 1 when a last-good batch skips the
	// retry (or on a 401). The failure line reports it, because the kind
	// K11 check and an operator both read that line to tell a single
	// restart pull from a retry loop.
	attempts := 0
	for attempt := 1; ; attempt++ {
		attempts = attempt
		secrets, notModified, wsCfg, adminPrompt, allowedDirs, agentRoles, fetchErr = fetchBootstrapSecrets(context.Background(), *apiURL, *workspaceID, string(token), priorHash)
		if fetchErr == nil || hasPriorBatch || attempt >= bootstrapFetchAttempts || errors.Is(fetchErr, errBootstrapUnauthorized) {
			break
		}
		_, _ = fmt.Fprintf(stderr, "bootstrap: fetch attempt %d/%d failed: %v\n", attempt, bootstrapFetchAttempts, fetchErr)
		time.Sleep(bootstrapFetchRetryBackoff * time.Duration(attempt))
	}
	if err := fetchErr; err != nil {
		if hasPriorBatch {
			// Resume-within-pod doctrine (US-70.2): a prior batch on disk is
			// the last-good state — a failed pull keeps it; only the absence
			// of any prior batch degrades to an empty one.
			_, _ = fmt.Fprintf(stderr, "bootstrap: fetch failed after %d attempt(s): %v; keeping last-good batch at %s\n", attempts, err, *out)
			return 0
		}
		_, _ = fmt.Fprintf(stderr, "bootstrap: fetch failed after %d attempt(s): %v\n", attempts, err)
		writeEmptySecrets(*out, stderr)
		return 0
	}

	if notModified {
		// The manifest is unchanged since the revision inside the prior
		// envelope: the file stays byte-for-byte, and nothing else is
		// written — workspace-config / admin-prompt / allowed-dirs changes
		// ride a fresh 200 (mid-life prompt changes already require a
		// restart today).
		_, _ = fmt.Fprintf(stderr, "bootstrap: secrets unchanged (304), keeping %s\n", *out)
		return 0
	}

	if err := atomicWriteSecrets(*out, secrets, 0o600); err != nil {
		_, _ = fmt.Fprintf(stderr, "bootstrap: failed to write secrets.json: %v\n", err)
		return 0
	}

	if len(wsCfg) > 0 && string(wsCfg) != "null" {
		cfgPath := filepath.Join(filepath.Dir(*out), "workspace-config.json")
		if err := atomicWriteSecrets(cfgPath, wsCfg, 0o600); err != nil {
			_, _ = fmt.Fprintf(stderr, "bootstrap: failed to write workspace-config.json: %v\n", err)
		}
	}

	if adminPrompt != "" {
		if err := atomicWriteSecrets(*adminPromptOut, []byte(adminPrompt), 0o640); err != nil {
			_, _ = fmt.Fprintf(stderr, "bootstrap: failed to write admin-prompt.md: %v\n", err)
		} else {
			_, _ = fmt.Fprintf(stderr, "bootstrap: wrote admin prompt (%d bytes)\n", len(adminPrompt))
		}
	}

	if len(allowedDirs) > 0 {
		dirsJSON, mErr := json.Marshal(allowedDirs)
		if mErr != nil {
			_, _ = fmt.Fprintf(stderr, "bootstrap: failed to marshal allowed-dirs: %v\n", mErr)
		} else if err := atomicWriteSecrets(*allowedDirsOut, dirsJSON, 0o640); err != nil {
			_, _ = fmt.Fprintf(stderr, "bootstrap: failed to write allowed-dirs.json: %v\n", err)
		} else {
			_, _ = fmt.Fprintf(stderr, "bootstrap: wrote allowed-dirs (%d patterns)\n", len(allowedDirs))
		}
	}

	if len(agentRoles) > 0 && string(agentRoles) != "null" {
		if err := atomicWriteSecrets(*agentRolesOut, agentRoles, 0o640); err != nil {
			_, _ = fmt.Fprintf(stderr, "bootstrap: failed to write agent-roles.json: %v\n", err)
		} else {
			_, _ = fmt.Fprintf(stderr, "bootstrap: wrote agent-roles (%d bytes)\n", len(agentRoles))
		}
	}

	_, _ = fmt.Fprintf(stderr, "bootstrap: success, %d bytes secrets\n", len(secrets))
	return 0
}

// fetchBootstrapSecrets POSTs the conditional bootstrap request. It
// returns notModified=true on 304 (caller keeps the prior file); the
// secrets payload of a 200 is written verbatim by the caller — envelope
// or legacy bare array, both are the exact bytes to persist.
func fetchBootstrapSecrets(ctx context.Context, apiURL, workspaceID, token, clientManifestHash string) (json.RawMessage, bool, json.RawMessage, string, []string, json.RawMessage, error) {
	body, err := json.Marshal(bootstrapRequest{
		WorkspaceID:        workspaceID,
		ContractVersion:    bootstrapContractV2,
		ClientManifestHash: clientManifestHash,
	})
	if err != nil {
		return nil, false, nil, "", nil, nil, err
	}
	// Test binaries never reach a live platform (testguard).
	if err := testguard.CheckEndpoint(apiURL); err != nil {
		return nil, false, nil, "", nil, nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	//nolint:gosec // G704: apiURL is controller-set via LLMSAFESPACE_API_URL env var, not user-controllable
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/internal/v1/pod-bootstrap", bytes.NewReader(body))
	if err != nil {
		return nil, false, nil, "", nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	//nolint:gosec // G704: apiURL is controller-set, not user-controllable
	resp, err := client.Do(req)
	if err != nil {
		return nil, false, nil, "", nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotModified {
		return nil, true, nil, "", nil, nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, false, nil, "", nil, nil, errBootstrapUnauthorized
		}
		return nil, false, nil, "", nil, nil, fmt.Errorf("API returned %d", resp.StatusCode)
	}

	var result bootstrapResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, false, nil, "", nil, nil, fmt.Errorf("decode response: %w", err)
	}

	if len(result.Secrets) == 0 {
		result.Secrets = json.RawMessage("[]")
	}
	return result.Secrets, false, result.WorkspaceConfig, result.AdminPrompt, result.AllowedExternalDirectories, result.AgentRoles, nil
}

// readPriorBatch inspects the existing batch file in one read:
// exists reports whether a non-empty batch (envelope or legacy) is on
// disk — the last-good state a failed pull must keep — and manifestHash
// carries the prior ENVELOPE revision's manifest hash for the
// conditional presentation ("" for legacy arrays, absent files, and
// unparseable content — nothing to present, the 200 overwrites).
func readPriorBatch(path string) (manifestHash string, exists bool) {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return "", false
	}
	var envelope struct {
		Entries  json.RawMessage `json:"entries"`
		Revision *struct {
			ManifestHash string `json:"manifestHash"`
		} `json:"revision"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Entries == nil || envelope.Revision == nil {
		return "", true
	}
	return envelope.Revision.ManifestHash, true
}

func writeEmptySecrets(path string, stderr io.Writer) {
	if err := atomicWriteSecrets(path, []byte("[]"), 0o600); err != nil {
		// Never-block-boot holds, but silence here cost a day of K11
		// triage (kind run 3): a 0750 rt/ made the empty-batch write
		// fail invisibly, so the sidecar restart guard never held.
		_, _ = fmt.Fprintf(stderr, "bootstrap: empty-batch write FAILED at %s: %v (restart guard will not hold)\n", path, err)
	}
}

// atomicWriteSecrets writes path atomically (temp + rename) with perm.
// 0600 for credential payloads; 0640 for the design-0051 boot pair
// (admin-prompt, allowed-dirs) that the uid-2000 sidecar must read even
// though the bootstrap init container (their writer) runs uid 1000 —
// the pod's shared gid 1000 is the read bridge.
func atomicWriteSecrets(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".bootstrap-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
