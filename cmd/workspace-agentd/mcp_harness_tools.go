package main

// mcp_harness_tools.go — harness_list / harness_enabled_set on the
// in-workspace agent MCP surface (/v1/mcp, both harness legs;
// tsk-torrid-sapling-kicks, owner ruling 2026-12-27 "fix mcp too").
//
// This surface is NOT served from pkg/mcp: agentd hand-rolls its own
// JSON-RPC catalog (mcp_server.go) and reaches the platform over the
// pod-identity internal routes with the pod's projected SA token. The
// platform MCP server's twins (pkg/mcp/harness_tools.go) ride the
// user's API key against the public routes. Same names, same
// descriptions (pinned equal by TestHarnessTools_DescriptionsMatchPlatformMCP),
// same auth rules:
//
//   - harness_list         GET /internal/v1/harnesses — any pod (any owner);
//   - harness_enabled_set  PUT /internal/v1/harnesses/enabled — the API
//     resolves the pod's OWNER and requires the platform admin role
//     (403 otherwise, passed through verbatim). The workspace identity
//     comes from pod env, never from tool arguments.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const mcpHarnessCallTimeout = 15 * time.Second

const (
	harnessListToolDescription       = "List every coding-agent harness the platform knows (the harness registry) with two flags each: enabled = offered for NEW workspaces (and workspaces not yet bound), locked = always enabled and not removable (opencode, the default harness). Also returns the effective enabled list. If the instance's harness setting could not be read, the list is the opencode-only fallback and a note says so (a configured harness such as pi is then hidden until the read recovers). Any authenticated user. Workspaces that are already bound keep their harness for life — this list never changes them."
	harnessEnabledSetToolDescription = "Set which harnesses this instance offers for NEW workspaces. Pass the FULL desired list of harness ids (not a delta) — e.g. [\"opencode\", \"pi\"] to offer pi, [\"opencode\"] to withdraw it. opencode is always kept even if omitted. Unknown ids are rejected with an error naming the valid ones (call harness_list first). Writes the harness.enabled instance setting through the platform's admin settings API and returns the effective list. Platform-admin only — a non-admin caller gets a 403. Existing bound workspaces keep their harness; only new binds see the change."
)

// harnessTools are the catalog entries (appended in mcpToolCatalog).
func harnessTools() []mcpTool {
	return []mcpTool{
		{
			Name:        "harness_list",
			Annotations: annot(true, false, true),
			Description: harnessListToolDescription,
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "harness_enabled_set",
			Annotations: annot(false, false, true),
			Description: harnessEnabledSetToolDescription,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"harnesses": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "FULL desired list of enabled harness ids (registry ids from harness_list, e.g. opencode, pi). opencode is always kept.",
					},
				},
				"required": []string{"harnesses"},
			},
		},
	}
}

// dispatchHarnessTool routes the two harness tools; handled=false for
// any other name. The workspace identity comes from pod env, never from
// args (the rename_workspace rule) — only the desired list is read.
func dispatchHarnessTool(ctx context.Context, name string, args map[string]any) (out string, handled bool, err error) {
	switch name {
	case "harness_list":
		out, err = mcpHarnessList(ctx)
		return out, true, err
	case "harness_enabled_set":
		out, err = mcpHarnessEnabledSet(ctx, args)
		return out, true, err
	}
	return "", false, nil
}

// harnessCatalogWire is the API's catalog shape (pkg/types.HarnessCatalog).
type harnessCatalogWire struct {
	Harnesses []struct {
		ID          string `json:"id"`
		Description string `json:"description"`
		Enabled     bool   `json:"enabled"`
		Locked      bool   `json:"locked"`
		// Deliverable/UnavailableReason (tsk-crimson-tanker-endures):
		// whether this deployment's controller can build the harness.
		Deliverable       bool   `json:"deliverable"`
		UnavailableReason string `json:"unavailableReason,omitempty"`
	} `json:"harnesses"`
	Enabled        []string `json:"enabled"`
	Fallback       bool     `json:"fallback,omitempty"`
	FallbackReason string   `json:"fallbackReason,omitempty"`
	Note           string   `json:"note,omitempty"`
}

func harnessFallbackNoteWire(c *harnessCatalogWire) string {
	if !c.Fallback {
		return ""
	}
	return "FALLBACK: the instance's harness.enabled setting could not be read, so this is the opencode-only fallback, not the configured set — any other enabled harness is hidden from new-workspace pickers until the read recovers (" + c.FallbackReason + ")"
}

// harnessUndeliverableNoteWire names every enabled harness the
// controller cannot deliver — enabled is not offered (the pkg/mcp
// twin, harnessUndeliverableNote).
func harnessUndeliverableNoteWire(c *harnessCatalogWire) string {
	var parts []string
	for _, e := range c.Harnesses {
		if e.Enabled && !e.Deliverable && e.UnavailableReason != "" {
			parts = append(parts, e.ID+" is enabled but NOT offered: "+e.UnavailableReason)
		}
	}
	return strings.Join(parts, "; ")
}

// harnessPodEnv resolves the pod identity inputs every harness call
// needs (the rename_workspace precedent).
func harnessPodEnv(tool string) (workspaceID, apiURL, token string, err error) {
	workspaceID = strings.TrimSpace(os.Getenv("WORKSPACE_ID"))
	if workspaceID == "" {
		return "", "", "", fmt.Errorf("%s unavailable: WORKSPACE_ID is not set in this pod", tool)
	}
	apiURL = strings.TrimSpace(os.Getenv("LLMSAFESPACE_API_URL"))
	if apiURL == "" {
		return "", "", "", fmt.Errorf("%s unavailable: LLMSAFESPACE_API_URL is not set in this pod", tool)
	}
	raw, rerr := os.ReadFile(bootstrapTokenPathFromEnv())
	if rerr != nil {
		return "", "", "", fmt.Errorf("%s unavailable: pod SA token unreadable: %w", tool, rerr)
	}
	return workspaceID, strings.TrimSuffix(apiURL, "/"), strings.TrimSpace(string(raw)), nil
}

// harnessAPICall performs one pod-identity call and decodes the catalog.
// Non-2xx answers are returned as errors carrying the platform's own
// error text (the 403 "requires the platform admin role", the 400
// naming the valid ids) so the agent can self-correct.
func harnessAPICall(ctx context.Context, tool, method, path string, body any) (*harnessCatalogWire, error) {
	_, apiURL, token, err := harnessPodEnv(tool)
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		b, merr := json.Marshal(body)
		if merr != nil {
			return nil, merr
		}
		reader = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, mcpHarnessCallTimeout)
	defer cancel()
	//nolint:gosec // G704: apiURL is controller-set via LLMSAFESPACE_API_URL env, not tool-controllable (rename_workspace precedent)
	req, err := http.NewRequestWithContext(ctx, method, apiURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("failed to build %s request: %w", tool, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: controller-set origin, see above
	if err != nil {
		return nil, fmt.Errorf("failed to reach the platform: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(raw))
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, fmt.Errorf("platform returned %d for %s: %s", resp.StatusCode, tool, msg)
	}
	var cat harnessCatalogWire
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, fmt.Errorf("%s: undecodable platform response: %w", tool, err)
	}
	return &cat, nil
}

// mcpHarnessList serves harness_list.
func mcpHarnessList(ctx context.Context) (string, error) {
	workspaceID, _, _, err := harnessPodEnv("harness_list")
	if err != nil {
		return "", err
	}
	cat, err := harnessAPICall(ctx, "harness_list", http.MethodGet,
		"/internal/v1/harnesses?workspaceID="+url.QueryEscape(workspaceID), nil)
	if err != nil {
		return "", err
	}
	var notes []string
	for _, n := range []string{harnessUndeliverableNoteWire(cat), harnessFallbackNoteWire(cat)} {
		if n != "" {
			notes = append(notes, n)
		}
	}
	cat.Note = strings.Join(notes, "; ")
	out, _ := json.Marshal(cat)
	return string(out), nil
}

// mcpHarnessEnabledSet serves harness_enabled_set: the FULL desired
// list goes to the API, which keeps opencode, rejects unknown ids (400
// naming the valid ones) and requires the pod owner to be a platform
// admin (403).
func mcpHarnessEnabledSet(ctx context.Context, args map[string]any) (string, error) {
	raw, ok := argSlice(args, "harnesses")
	if !ok {
		return "", fmt.Errorf("harnesses is required: the FULL desired list of harness ids, e.g. [\"opencode\", \"pi\"]")
	}
	desired := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("harnesses must be an array of strings (harness ids)")
		}
		desired = append(desired, strings.TrimSpace(s))
	}
	workspaceID, _, _, err := harnessPodEnv("harness_enabled_set")
	if err != nil {
		return "", err
	}
	cat, err := harnessAPICall(ctx, "harness_enabled_set", http.MethodPut, "/internal/v1/harnesses/enabled",
		map[string]any{"workspaceID": workspaceID, "enabled": desired})
	if err != nil {
		return "", err
	}
	asked := map[string]bool{}
	for _, d := range desired {
		asked[d] = true
	}
	var notes []string
	for _, h := range cat.Harnesses {
		if h.Locked && !asked[h.ID] {
			notes = append(notes, h.ID+" kept (locked — always enabled)")
		}
	}
	notes = append(notes, "workspaces already bound keep their harness; only new binds see this list")
	if un := harnessUndeliverableNoteWire(cat); un != "" {
		notes = append(notes, un)
	}
	if fb := harnessFallbackNoteWire(cat); fb != "" {
		notes = append(notes, fb)
	}
	cat.Note = strings.Join(notes, "; ")
	out, _ := json.Marshal(cat)
	return string(out), nil
}
