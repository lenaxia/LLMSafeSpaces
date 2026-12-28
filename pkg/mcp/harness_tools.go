// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// harness_tools.go — harness_list / harness_enabled_set
// (tsk-torrid-sapling-kicks, owner ruling 2026-12-27 "fix mcp too").
// The instance's harness offer (which harnesses the new-workspace
// picker offers) had no MCP surface: a deployed pi stayed unoffered on
// llmsafespaces-ops-prod because nothing short of a hand-issued admin
// PUT could enable it. The in-workspace agent twins live in
// cmd/workspace-agentd (mcp_harness_tools.go) — same names, same auth
// rules, over the pod-identity routes.

// HarnessListDescription / HarnessEnabledSetDescription are shared with
// the agentd twins so the two surfaces describe one contract.
const (
	HarnessListDescription       = "List every coding-agent harness the platform knows (the harness registry) with two flags each: enabled = offered for NEW workspaces (and workspaces not yet bound), locked = always enabled and not removable (opencode, the default harness). Also returns the effective enabled list. If the instance's harness setting could not be read, the list is the opencode-only fallback and a note says so (a configured harness such as pi is then hidden until the read recovers). Any authenticated user. Workspaces that are already bound keep their harness for life — this list never changes them."
	HarnessEnabledSetDescription = "Set which harnesses this instance offers for NEW workspaces. Pass the FULL desired list of harness ids (not a delta) — e.g. [\"opencode\", \"pi\"] to offer pi, [\"opencode\"] to withdraw it. opencode is always kept even if omitted. Unknown ids are rejected with an error naming the valid ones (call harness_list first). Writes the harness.enabled instance setting through the platform's admin settings API and returns the effective list. Platform-admin only — a non-admin caller gets a 403. Existing bound workspaces keep their harness; only new binds see the change."
)

var harnessListTool = mcp.NewTool("harness_list",
	mcp.WithDescription(HarnessListDescription),
)

var harnessEnabledSetTool = mcp.NewTool("harness_enabled_set",
	mcp.WithDescription(HarnessEnabledSetDescription),
	mcp.WithArray("harnesses", mcp.Required(), mcp.WithStringItems(),
		mcp.Description("FULL desired list of enabled harness ids (registry ids from harness_list, e.g. opencode, pi). opencode is always kept.")),
)

// harnessListResult is the harness_list / harness_enabled_set payload:
// the catalog plus an optional human note.
type harnessListResult struct {
	*HarnessCatalogResp
	Note string `json:"note,omitempty"`
}

func harnessFallbackNote(cat *HarnessCatalogResp) string {
	if !cat.Fallback {
		return ""
	}
	return "FALLBACK: the instance's harness.enabled setting could not be read, so this is the opencode-only fallback, not the configured set — any other enabled harness is hidden from new-workspace pickers until the read recovers (" + cat.FallbackReason + ")"
}

// harnessUndeliverableNote names every ENABLED harness this
// deployment's controller cannot deliver (tsk-crimson-tanker-endures):
// enabling it is accepted, but it is not offered until the controller
// topology changes — the caller must not read "saved" as "offered".
func harnessUndeliverableNote(cat *HarnessCatalogResp) string {
	var parts []string
	for _, e := range cat.Harnesses {
		if e.Enabled && !e.Deliverable && e.UnavailableReason != "" {
			parts = append(parts, e.ID+" is enabled but NOT offered: "+e.UnavailableReason)
		}
	}
	return strings.Join(parts, "; ")
}

func joinNotes(notes ...string) string {
	var out []string
	for _, n := range notes {
		if n != "" {
			out = append(out, n)
		}
	}
	return strings.Join(out, "; ")
}

func (h *handlers) harnessList(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cat, err := h.client.ListHarnesses(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to list harnesses: %v", err)), nil
	}
	out, _ := json.Marshal(harnessListResult{HarnessCatalogResp: cat, Note: joinNotes(harnessUndeliverableNote(cat), harnessFallbackNote(cat))})
	return mcp.NewToolResultText(string(out)), nil
}

func (h *handlers) harnessEnabledSet(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	raw, ok := req.GetArguments()["harnesses"].([]any)
	if !ok {
		return mcp.NewToolResultError("harnesses is required: the FULL desired list of harness ids, e.g. [\"opencode\", \"pi\"]"), nil
	}
	desired := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			return mcp.NewToolResultError("harnesses must be an array of strings (harness ids)"), nil
		}
		desired = append(desired, strings.TrimSpace(s))
	}

	// The registry vocabulary comes from the server (no hand-spelled
	// list here to drift); the server re-validates on the write anyway.
	before, err := h.client.ListHarnesses(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to read the harness registry: %v", err)), nil
	}
	resolved, droppedLocked, unknown := resolveHarnessList(before, desired)
	if len(unknown) > 0 {
		return mcp.NewToolResultError(fmt.Sprintf("unknown harness id(s) %s; valid ids: %s (opencode is always kept)",
			strings.Join(unknown, ", "), strings.Join(catalogIDs(before), ", "))), nil
	}

	if err := h.client.SetEnabledHarnesses(ctx, resolved); err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to set enabled harnesses: %v", err)), nil
	}

	after, err := h.client.ListHarnesses(ctx)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("enabled harnesses saved as %v, but re-reading the effective list failed: %v", resolved, err)), nil
	}
	notes := []string{"workspaces already bound keep their harness; only new binds see this list"}
	if len(droppedLocked) > 0 {
		notes = append([]string{strings.Join(droppedLocked, ", ") + " kept (locked — always enabled)"}, notes...)
	}
	if un := harnessUndeliverableNote(after); un != "" {
		notes = append(notes, un)
	}
	if fb := harnessFallbackNote(after); fb != "" {
		notes = append(notes, fb)
	}
	out, _ := json.Marshal(harnessListResult{HarnessCatalogResp: after, Note: strings.Join(notes, "; ")})
	return mcp.NewToolResultText(string(out)), nil
}

// resolveHarnessList turns the caller's full desired list into the
// write value: registry order, de-duplicated, every locked harness kept.
// Returns the locked ids the caller omitted and every unknown id
// (quoted) so the error can name them all.
func resolveHarnessList(cat *HarnessCatalogResp, desired []string) (resolved, keptLocked, unknown []string) {
	want := make(map[string]bool, len(desired))
	known := make(map[string]bool, len(cat.Harnesses))
	for _, e := range cat.Harnesses {
		known[e.ID] = true
	}
	seenUnknown := map[string]bool{}
	for _, d := range desired {
		if !known[d] {
			if !seenUnknown[d] {
				seenUnknown[d] = true
				unknown = append(unknown, fmt.Sprintf("%q", d))
			}
			continue
		}
		want[d] = true
	}
	for _, e := range cat.Harnesses {
		if e.Locked && !want[e.ID] {
			keptLocked = append(keptLocked, e.ID)
			want[e.ID] = true
		}
		if want[e.ID] {
			resolved = append(resolved, e.ID)
		}
	}
	return resolved, keptLocked, unknown
}

func catalogIDs(cat *HarnessCatalogResp) []string {
	ids := make([]string, 0, len(cat.Harnesses))
	for _, e := range cat.Harnesses {
		ids = append(ids, e.ID)
	}
	return ids
}
