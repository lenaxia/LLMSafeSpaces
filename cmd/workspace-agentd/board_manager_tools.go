// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// board_manager_tools.go — the manager board tools' dispatch: session
// identity RESOLUTION for audit attribution (never a gate — the
// manager-grant RBAC concept is repealed, ruling 2026-10-27 /
// tsk-copper-refectory-generates), verbatim body passthrough with the
// resolver stamps, and one wire call per tool over the pod-identity
// seam. The platform validates; agentd re-models nothing (the
// mcpAutomation discipline).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/lenaxia/llmsafespaces/pkg/agent/opencode"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"go.uber.org/zap"
)

// boardManagerSession resolves the calling session's identity for a
// manager tool call — ATTRIBUTION ONLY, never a refusal (the #1747 §5
// manager gate is repealed, ruling 2026-10-27 /
// tsk-copper-refectory-generates: a workspace pod is single-tenant,
// every session shares one credential, and an identity-grant layer over
// a shared credential is theater; if a task impersonates another
// session that is the user's prompting issue). The harness-attested
// injected identity wins over any declared copy (the send_message
// pattern); the DECLARED fallback (degraded pod, plugin absent) may be
// typed as a 3-word phrase or alias — it resolves through the same
// §4.4 precedence as every other caller-typed session ref before it
// feeds the platform wire (#1816: every id-taking surface accepts
// phrases). An unresolvable declared ref degrades to empty
// attribution, loudly noted — the call still proceeds.
func boardManagerSession(ctx context.Context, password, name string, body map[string]any) string {
	injected, _ := body["lsp_injected_session"].(string)
	// sessionId is canonical; session_id is its one-release legacy
	// alias, gated on sessionId's ABSENCE — narrower than argStr's
	// wrong-type case: a present-but-mistyped sessionId degrades to
	// empty attribution rather than consulting the alias.
	declared, _ := body["sessionId"].(string)
	if _, present := body["sessionId"]; !present {
		declared, _ = body["session_id"].(string)
	}
	sid := strings.TrimSpace(injected)
	if sid == "" {
		sid = strings.TrimSpace(declared)
		if sid != "" {
			resolved, rerr := resolveSessionRef(ctx, password, sid)
			if rerr != nil {
				logBoardAttributionLoss(name, sid, rerr)
				return ""
			}
			sid = resolved
		}
	}
	return sid
}

// logBoardAttributionLoss notes a declared session ref that could not
// be resolved: the manager call proceeds (attribution-only identity),
// but the audit actor lands unattributed — the note keeps that
// visible instead of silently degrading.
func logBoardAttributionLoss(name, ref string, err error) {
	log.Warn("board manager dispatch: declared session ref did not resolve — proceeding with empty audit attribution",
		zap.String("tool", name),
		zap.String("ref", ref),
		zap.Error(err))
}

// boardWorkerSelfCertificationPin is the ONE surviving registry
// refusal (ruling 2026-10-27 / tsk-copper-refectory-generates): the
// manager-grant gate is gone — every manager tool opens to any
// in-workspace session, spawned workers included — EXCEPT the
// reviewer-grant widening this pin refuses: a spawned board worker
// self-certifying its own work through ANY manager shape that writes
// met flags — the board_update_story inline setCriteriaMet check-off,
// a board_update_story patchFile acceptanceCriteria replace (met flags
// ride the replace; Service.UpdateTask rewrites the set wholesale
// with no persona guard), and the CREATE shapes (board_create_story
// bodyFile, board_import_plan planFile task items) whose pre-met
// criteria would author done-ready rows with zero reviewer
// involvement (PR review rounds r2–r4: the pin must watch every
// shape the dispatch surface executes — wrapper keys, sibling
// fields, sibling tools). #1946's grant stays reviewer-persona-only.
// Non-worker pre-met creates stay legal (the platform surface
// deliberately supports importing completed work). The update-side
// replace arm is PRESENCE-based — a worker's met:false-only rewording
// refuses too (fail-closed over-breadth, accepted for a pin).
//
// Runs INSIDE dispatchBoardManagerTool on the post-file-merge args —
// one parse shared between pin and wire body (no TOCTOU window
// between a pin read and the dispatch read), with the caller's
// already-resolved identity (no double resolve).
func boardWorkerSelfCertificationPin(name, sid string, args map[string]any) error {
	if sid == "" || !boardWorkerSessions.isWorker(sid) {
		return nil
	}
	switch name {
	case "board_update_story":
		// tsk-fuzzy-rodeo-pricks: forgiving a strike is a manager's
		// judgment about a worker's attempt — a spawned board worker
		// never forgives (its own or a sibling's) strikes.
		if _, ok := args["forgiveStrike"]; ok {
			return fmt.Errorf("%s failed: forgiveStrike is a manager action — a spawned board worker may not forgive strikes (tsk-fuzzy-rodeo-pricks)", name)
		}
		if _, ok := args["setCriteriaMet"]; ok {
			return fmt.Errorf("%s failed: task-worker self-certification stays refused — criteria-met recording is the reviewer-persona claim's scoped grant (issue #1946); a spawned board worker may not check off its own work through the manager shape (ruling 2026-10-27, tsk-copper-refectory-generates)", name)
		}
		if _, ok := args["acceptanceCriteria"]; ok {
			return fmt.Errorf("%s failed: task-worker self-certification stays refused — a patchFile acceptanceCriteria replace rewrites met flags with no persona guard (issue #1946); a spawned board worker may not re-write its own criteria through the manager shape (ruling 2026-10-27, tsk-copper-refectory-generates)", name)
		}
	case "board_create_story":
		if anyCriterionMetTrue(args["acceptanceCriteria"]) {
			return fmt.Errorf("%s failed: task-worker self-certification stays refused — a pre-met criterion authors a done-ready row with no reviewer involvement (issue #1946); a spawned board worker may not create its own work pre-certified (ruling 2026-10-27, tsk-copper-refectory-generates)", name)
		}
	case "board_import_plan":
		tasks, _ := args["tasks"].([]any)
		for _, t := range tasks {
			task, ok := t.(map[string]any)
			if !ok {
				continue
			}
			if anyCriterionMetTrue(task["acceptanceCriteria"]) {
				return fmt.Errorf("%s failed: task-worker self-certification stays refused — a pre-met criterion authors a done-ready row with no reviewer involvement (issue #1946); a spawned board worker may not import its own work pre-certified (ruling 2026-10-27, tsk-copper-refectory-generates)", name)
			}
		}
	}
	return nil
}

// anyCriterionMetTrue reports whether a criteria array carries any
// explicit met:true entry (the pre-met create shapes; absent/false
// flags are ordinary backlog criteria and stay legal).
func anyCriterionMetTrue(v any) bool {
	criteria, ok := v.([]any)
	if !ok {
		return false
	}
	for _, c := range criteria {
		if m, ok := c.(map[string]any); ok {
			if met, _ := m["met"].(bool); met {
				return true
			}
		}
	}
	return false
}

// boardArgs unwraps the documented flat argument form, tolerating the
// nested {"project"|"epic"|"task"|"plan": {...}} wrapper
// (passThroughBody's convention, boardToolArgs' generalized form).
func boardArgs(body map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		if nested, ok := body[k].(map[string]any); ok {
			return nested
		}
	}
	return body
}

// boardRefArg extracts a validated path reference argument.
func boardRefArg(args map[string]any, key string) string {
	ref, _ := args[key].(string)
	return strings.TrimSpace(ref)
}

// boardBoolArg reads an optional boolean argument.
func boardBoolArg(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

// boardWireBody marshals the caller's argument set for verbatim wire
// submission (minus the routing/identity fields agentd owns).
func boardWireBody(args map[string]any) []byte {
	clean := make(map[string]any, len(args))
	for k, v := range args {
		// Strip BOTH identity spellings (camelCase canonical + the
		// one-release snake alias) — neither the injected stamp nor a
		// caller-echoed identity key ever rides the platform wire.
		if k == "lsp_injected_session" || k == "sessionId" || k == "session_id" {
			continue
		}
		clean[k] = v
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// --- the file-crud cutover: payload files are the only payload path ------

// boardFileSpec is one manager tool's payload-file contract: fileKey
// names the payload file param ("" = the tool admits NO file param —
// its arguments are small scalars); inline are the keys allowed INLINE
// (routing keys + control-plane scalars + identity plumbing) —
// everything else inline is refused (the cutover's core guarantee).
// The PAYLOAD field vocabulary is not restated here: the compiled
// schemas in board_payload_schema.go (pinned to the platform DTOs by
// the parity test) are its single source of truth.
type boardFileSpec struct {
	fileKey string
	inline  []string
}

// boardIdentityInlineKeys: identity plumbing consumed by
// boardManagerSession/boardWireBody before the wire — tolerated
// inline on every tool, never part of the payload question.
var boardIdentityInlineKeys = []string{"lsp_injected_session", "sessionId", "session_id"}

// boardToolFileSpec returns the tool's file contract. requestId rides
// the file with the payload (it is part of the platform DTO on every
// manager route); setCriteriaMet and dryRun are control-plane
// (index-addressed / carve-out-gating) and stay INLINE ONLY — a file
// spelling of them would be silently unread by the routing/control
// reads, the exact silent-drop class this resolver refuses.
func boardToolFileSpec(name string) boardFileSpec {
	switch name {
	case "board_create_story":
		return boardFileSpec{fileKey: "bodyFile", inline: []string{"epicId"}}
	case "board_create_epic":
		return boardFileSpec{fileKey: "bodyFile", inline: []string{"projectId"}}
	case "board_update_story":
		return boardFileSpec{fileKey: "patchFile", inline: []string{"taskId", "shortId", "claimToken", "setCriteriaMet", "forgiveStrike"}}
	case "board_update_epic":
		return boardFileSpec{fileKey: "patchFile", inline: []string{"epicId"}}
	case "board_import_plan":
		return boardFileSpec{fileKey: "planFile", inline: []string{"projectId", "dryRun"}}
	case "board_set_config":
		// The config override map rides its file (design 0070); the
		// tier selector + project addressing are routing keys, inline
		// only (a file spelling would be silently unread by the wire
		// call's routing reads — the placement rule).
		return boardFileSpec{fileKey: "configFile", inline: []string{"tier", "projectId"}}
	}
	return boardFileSpec{}
}

// admittedFileKeys prose names a tool's admitted file params for the
// stray-key refusal (never a bare "no" — the caller learns the shape).
func (s boardFileSpec) admittedFileKeys() string {
	if s.fileKey == "" {
		return "no file params"
	}
	return s.fileKey
}

// resolveBoardToolFileArgs enforces one manager tool's payload-file
// contract on args and merges the file's fields in for the verbatim
// wire body:
//
//   - stray file keys refused on EVERY tool (a *File/*_file spelling
//     the tool does not admit is a caller mistake — refused loudly,
//     never silently dropped onto the wire);
//   - on the five payload-bearing tools the payload file is REQUIRED
//     (absence → the write→validate→submit workflow hint) and inline
//     PAYLOAD keys are refused (routing + control-plane + identity
//     keys are the inline vocabulary);
//   - the payload file's JSON is strict-decoded (single document,
//     duplicate keys refused, object top level), then runs THE SAME
//     validator as board_validate_file — any severity=error finding
//     refuses the wire call locally, embedding the identical report
//     (nested file keys, routing/control keys in the file, unknown
//     fields, shape and cap violations are the schema's findings).
//
// The consumed (anchored) path returns for the cleanup hook; "" when
// no file was consumed.
func resolveBoardToolFileArgs(name string, args map[string]any) (string, error) {
	spec := boardToolFileSpec(name)
	// Deterministic refusal order: sorted keys, never map order.
	for _, k := range slices.Sorted(maps.Keys(args)) {
		if isBoardFileParamKey(k) && k != spec.fileKey {
			return "", fmt.Errorf("%s is not admitted here (this tool accepts %s) — refusing rather than silently dropping it", k, spec.admittedFileKeys())
		}
	}
	if spec.fileKey == "" {
		return "", nil // small-scalar tool: no payload file support
	}
	// The cutover's core guarantee: payload structure NEVER rides
	// inline — only routing, control-plane, and identity keys may.
	for _, k := range slices.Sorted(maps.Keys(args)) {
		if k == spec.fileKey || slices.Contains(spec.inline, k) || slices.Contains(boardIdentityInlineKeys, k) {
			continue
		}
		return "", fmt.Errorf("%s no longer rides inline — payload fields ride in %s: write the JSON payload to a workspace file (write tool), check it with board_validate_file, then pass its path", k, spec.fileKey)
	}
	raw, present := args[spec.fileKey]
	// The bare criteria check-off is the one inline write that is NOT
	// payload structure (#1946/#1837 P2b: {index, met} is small,
	// index-addressed control-plane) — board_update_story admits it
	// without a patch file; every other call needs the file.
	// tsk-fuzzy-rodeo-pricks: the strike forgiveness {reason} is the
	// same class — a small manager control-plane write, inline only.
	controlPlaneOnly := name == "board_update_story" && (args["setCriteriaMet"] != nil || args["forgiveStrike"] != nil)
	if !present || raw == nil {
		if controlPlaneOnly {
			return "", nil
		}
		return "", fmt.Errorf("%s is required — write the JSON payload to a workspace file (write tool), check it with board_validate_file, then pass its path; payload fields no longer ride inline", spec.fileKey)
	}
	path, ok := raw.(string)
	if !ok || strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s must be a non-empty workspace file path", spec.fileKey)
	}
	delete(args, spec.fileKey) // consumed: no file spelling ever reaches the wire
	fields, consumed, err := resolveBoardPayloadFile(spec.fileKey, path)
	if err != nil {
		return "", err
	}
	// THE CRUD-TIME GATE (second amendment): the same validator
	// board_validate_file runs, on every payload file, before the wire
	// call. Error findings refuse locally — the refusal embeds the
	// identical report the tool would have returned; warnings do not
	// block. Validate-first is UX, not correctness.
	report := validateBoardPayload(boardOpForTool(name), fields)
	if report.hasErrors() {
		return "", fmt.Errorf("%s failed local validation — fix the payload file and re-submit (board_validate_file with op %q returns the same findings): %s",
			spec.fileKey, report.Op, boardValidateReportJSON(report))
	}
	for k, v := range fields {
		args[k] = v
	}
	return consumed, nil
}

// boardInjectCleanupWarning folds a failed payload-file deletion into
// the SUCCEEDED call's result as a "cleanup_warning" field — a delete
// failure warns, it never fails the call (the CRUD already landed).
//
// Design 0070 §2.4a: a consumed path under the LEGACY workspace root
// gets the pointed form, mode-honest (review r1 finding 4): in the
// SIDECAR topology (agentdRunsAsSidecar) that location can NEVER be
// auto-deleted (the /workspace mount is read-only, design 0055 M2) —
// the warning says so and points at the exchange dir. In
// single-container mode /workspace is RW, deletes there normally
// succeed, and a failure is likely transient — the warning says that
// instead of asserting a read-only that does not exist there.
func boardInjectCleanupWarning(res *opencode.AutomationResponse, path string, rmErr error) {
	warning := fmt.Sprintf("the call succeeded but its payload file could not be deleted: %v — remove %s yourself; the platform write has landed", rmErr, path)
	if boardPathIsLegacyWorkspace(path) {
		if agentdRunsAsSidecar {
			warning = fmt.Sprintf(
				"the call succeeded but its payload file could not be deleted: %v — %s is under the LEGACY workspace root, which is read-only to this platform process (sidecar mode, design 0055 M2): it cannot auto-delete there, now or later. Payload files live DIRECTLY under %s (the payload exchange dir; relative paths resolve against it); write them there and the file deletes itself after a successful call. This legacy location stays readable for one release; the cleanup chore for %s is yours.",
				rmErr, path, boardFileExchangeRoot, path)
		} else {
			warning = fmt.Sprintf(
				"the call succeeded but its payload file could not be deleted: %v — %s is under the workspace root, where deletes normally succeed in this (single-container) workspace, so the failure is likely transient; remove it yourself if it lingers. New payload files belong DIRECTLY under %s (the payload exchange dir), where they delete themselves after a successful call.",
				rmErr, path, boardFileExchangeRoot)
		}
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(res.Body), &obj); err == nil && obj != nil {
		obj["cleanup_warning"] = warning
		if b, mErr := json.Marshal(obj); mErr == nil {
			res.Body = string(b)
			return
		}
	}
	// Non-object (or empty) platform body: wrap, never drop the warning.
	out, _ := json.Marshal(map[string]any{"status": res.Status, "body": res.Body, "cleanup_warning": warning})
	res.Body = string(out)
}

// dispatchBoardManagerTool routes one manager tool to its seam call.
// The manager set is open to ANY in-workspace session (the #1747 §5
// manager grant is repealed, ruling 2026-10-27 /
// tsk-copper-refectory-generates); the resolved identity is audit
// attribution only.
func dispatchBoardManagerTool(ctx context.Context, client *opencode.Client, password, name string, body map[string]any, saToken, workspaceID string) (*opencode.AutomationResponse, error) {
	sessionID := boardManagerSession(ctx, password, name, body)
	args := boardArgs(body, "project", "epic", "task", "plan")

	// The file-crud cutover (design 0070): the payload file is the ONLY
	// payload path — stray file keys refused on every tool, inline
	// payload keys refused, the file strict-decoded and validated by
	// the same validator board_validate_file runs (error findings
	// refuse locally), its fields merged for the verbatim wire body,
	// and the consumed path remembered for the §2.4 cleanup hook.
	consumedPath, err := resolveBoardToolFileArgs(name, args)
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}

	// The #1946 pin, on the post-merge args: every met-flag-writing
	// shape (update check-off/replace, create/import pre-met) refuses
	// for spawned workers — see boardWorkerSelfCertificationPin.
	if err := boardWorkerSelfCertificationPin(name, sessionID, args); err != nil {
		return nil, err
	}

	wire := boardWireBody(args)

	res, err := boardManagerWireCall(ctx, client, name, saToken, workspaceID, sessionID, args, wire)
	if err != nil {
		return nil, err
	}
	// §2.4 cleanup: a successful call deletes its consumed payload
	// file — a retry referencing it gets the file-not-found hint
	// (pointing at board_list to confirm the landing). import_plan's
	// dryRun carve-out: a dry run mutates nothing; the file must
	// survive for the real run. Delete failure warns (folded into the
	// result body), never fails the succeeded call.
	if consumedPath != "" && (name != "board_import_plan" || !boardBoolArg(args, "dryRun")) {
		if rmErr := os.Remove(consumedPath); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			boardInjectCleanupWarning(res, consumedPath, rmErr)
		}
	}
	return res, nil
}

// boardSubscriptionEntity maps the tool vocabulary onto the wire enum
// (design 0076 §2): "story" (canonical, the board_*_story family's
// term) and "task" (the REST mirror) both map to the wire kind task —
// case-insensitive; anything else is a loud refusal naming the set.
func boardSubscriptionEntity(name string, raw any) (string, error) {
	s, _ := raw.(string)
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "story", board.SubEntityTask:
		return board.SubEntityTask, nil
	case board.SubEntityEpic:
		return board.SubEntityEpic, nil
	case board.SubEntityProject:
		return board.SubEntityProject, nil
	case "":
		return "", fmt.Errorf("%s failed: entity is required (story|task|epic|project, case-insensitive)", name)
	default:
		return "", fmt.Errorf("%s failed: entity %q is not one of story|task|epic|project (case-insensitive; story and task are the same kind)", name, s)
	}
}

// boardSubscriptionEvents extracts + locally fast-fails the per-kind
// event vocabulary (the store's closed set — 0071's discipline: no
// seam traffic on a bad event name) and returns the wire-ready set.
func boardSubscriptionEvents(name, kind string, raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s failed: events must be an array of strings (the %s vocabulary: %s)",
			name, kind, strings.Join(board.SubscriptionEventVocabulary(kind), ", "))
	}
	var events []string
	for _, v := range items {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%s failed: events entries must be strings (the %s vocabulary: %s)",
				name, kind, strings.Join(board.SubscriptionEventVocabulary(kind), ", "))
		}
		events = append(events, s)
	}
	if err := board.ValidateSubscriptionEvents(kind, events); err != nil {
		return nil, fmt.Errorf("%s failed: %s", name, err.Error())
	}
	return events, nil
}

// dispatchBoardSubscriptionTool routes the board-subscription verb
// pair (design 0076 §9) — the manager dispatch family's discipline
// (verbatim wire body, one wire call, the resolved session riding the
// wire) with the subscription-specific identity posture: the CALLER
// (resolved injected-only at mcpAutomation's head — never the
// declared fallback: a wrong guess registers a wrong durable edge) is
// the SUBSCRIBER. The story→task mapping runs before the wire; the
// event vocabulary fast-fails locally; the subtask exclusion runs at
// the agentd over the harness lineage (the platform's session_index
// consult re-runs it at admission — belt and suspenders, 0071 §4.6).
func dispatchBoardSubscriptionTool(ctx context.Context, client *opencode.Client, password, name string, body map[string]any, caller, saToken, workspaceID string) (*opencode.AutomationResponse, error) {
	if strings.TrimSpace(caller) == "" {
		return nil, fmt.Errorf("%s failed: no caller identity — the subscription tools require the platform-injected session (never a declared copy)", name)
	}
	args := boardArgs(body, "subscription")
	// The stray-*File refusal rides every dispatch (the design 0070
	// cutover's core guarantee — these tools are small-scalar, no
	// payload files).
	if _, err := resolveBoardToolFileArgs(name, args); err != nil {
		return nil, fmt.Errorf("%s failed: %w", name, err)
	}
	kind, err := boardSubscriptionEntity(name, args["entity"])
	if err != nil {
		return nil, err
	}
	entityRef := boardRefArg(args, "entityId")
	if entityRef == "" {
		return nil, fmt.Errorf("%s failed: entityId is required (the short id phrase or UUID — the same address forms the board tools accept)", name)
	}
	if name == "subscribe_board" {
		events, everr := boardSubscriptionEvents(name, kind, args["events"])
		if everr != nil {
			return nil, everr
		}
		// §4.6 subtask exclusion, the subscriber side: subtasks return
		// synchronously to their parent and never take wake-up turns.
		// The lineage pull folds into the 0071 notifier's facts (the
		// belt's other half).
		seam := seamClientWithPassword(password)
		parents, lerr := subscriptionLineage(ctx, seam)
		if lerr != nil {
			return nil, fmt.Errorf("%s failed: could not verify session lineage: %w", name, lerr)
		}
		if parents[caller] != "" {
			return nil, fmt.Errorf("%s failed: %w: subscriber %s is a subtask (subagents return to their parent, never take wake-up turns)",
				name, errNotifySubtaskSide, emitID(caller))
		}
		// The wire body: the wire-kind spelling + the caller's arguments
		// verbatim (identity keys stripped — the resolved session rides
		// the wire as the platform-stamped subscriber).
		wireArgs := maps.Clone(args)
		wireArgs["entity"] = kind
		if events == nil {
			delete(wireArgs, "events")
		} else {
			wireArgs["events"] = events
		}
		wire := boardWireBody(wireArgs)
		return client.BoardSubscribe(ctx, saToken, workspaceID, caller, wire)
	}
	// unsubscribe_board: the entity-addressed DELETE (one wire call —
	// the BoardRemoveDependency shape: the addressing rides the query,
	// the resolved subscriber rides the wire as audit + idempotence
	// key). The platform's idempotent-miss contract answers
	// not_subscribed for absent edges (a terminalized entity already
	// dropped them — a clean no-op, never an error).
	return client.BoardUnsubscribe(ctx, saToken, workspaceID, caller, kind, entityRef)
}

// boardManagerWireCall drives one manager tool's seam call — the wire
// contract is verbatim passthrough (boardWireBody) with agentd-owned
// routing fields; the platform validates, agentd re-models nothing.
func boardManagerWireCall(ctx context.Context, client *opencode.Client, name, saToken, workspaceID, sessionID string, args map[string]any, wire []byte) (*opencode.AutomationResponse, error) {
	switch name {
	case "board_list":
		return client.BoardManagerListTasks(ctx, saToken, workspaceID, sessionID,
			boardRefArg(args, "projectId"), boardRefArg(args, "stage"), boardRefArg(args, "failed"))
	case "board_list_projects":
		// #2309 (design 0078 §2): the scope-listing flag — the scope arm
		// rides the query explicitly (the default arm stamps
		// scope=workspace when the arg is absent — the wire never carries
		// an implicit arm; the platform validates the enum at its edge
		// too).
		scope, _ := args["scope"].(string)
		if scope == "" {
			scope = "workspace"
		}
		return client.BoardManagerListProjects(ctx, saToken, workspaceID, sessionID, scope)
	case "board_health":
		return client.BoardManagerHealth(ctx, saToken, workspaceID, sessionID)
	case "board_get_config":
		return client.BoardGetConfig(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"))
	case "board_set_config":
		// The tier selector rides the wire body with the config keys
		// (both stamped verbatim; the platform validates the tier and
		// the key vocabulary — agentd re-models nothing).
		return client.BoardSetConfig(ctx, saToken, workspaceID, sessionID, wire)
	case "board_create_project":
		return client.BoardCreateProject(ctx, saToken, workspaceID, sessionID, wire)
	case "board_update_project":
		return client.BoardUpdateProject(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), wire)
	case "board_adopt_project":
		// #1747 amended (design 0078 §4): the destination is STAMPED
		// platform-side from the pod identity — the wire body carries
		// only the optional requestId.
		return client.BoardAdoptProject(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), wire)
	case "board_project_archive":
		return client.BoardManagerProjectAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), "archive")
	case "board_project_unarchive":
		return client.BoardManagerProjectAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), "unarchive")
	case "board_project_pause":
		return client.BoardManagerProjectAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), "pause")
	case "board_project_resume":
		return client.BoardManagerProjectAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), "resume")
	case "board_create_epic":
		return client.BoardCreateEpic(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), wire)
	case "board_update_epic":
		return client.BoardUpdateEpic(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), wire)
	case "board_epic_activate":
		return client.BoardManagerEpicAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), "activate", wire)
	case "board_epic_pause":
		return client.BoardManagerEpicAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), "pause", wire)
	case "board_epic_archive":
		return client.BoardManagerEpicAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), "archive", wire)
	case "board_epic_unarchive":
		return client.BoardManagerEpicAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), "unarchive", wire)
	case "board_ack_epic_wrapup":
		// The wrap-up recursion cap's human ack (epic wrap-up review §8):
		// manager verb — reset the ledger, clear the flag and any parked
		// pointer, re-drain. The requestID rides the wire body verbatim.
		return client.BoardManagerEpicAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), "ack-wrapup", wire)
	case "board_delete_epic":
		return client.BoardDeleteEpic(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), boardBoolArg(args, "force"))
	case "board_create_story":
		return client.BoardCreateTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "epicId"), wire)
	case "board_update_story":
		return client.BoardUpdateTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), wire)
	case "board_add_dependency":
		return client.BoardAddDependency(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), wire)
	case "board_remove_dependency":
		return client.BoardRemoveDependency(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), boardRefArg(args, "dependsOn"))
	case "board_delete_story":
		return client.BoardDeleteTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), boardBoolArg(args, "reconnect"))
	case "board_move_stage":
		// #1832 WS2: the manager-grade move. The task ref rides the
		// path (taskId preferred, shortId tolerated — the worker
		// surface's pick order); {toStage, evidenceUrl, requestId}
		// ride the body.
		ref := boardRefArg(args, "taskId")
		if ref == "" {
			ref = boardRefArg(args, "shortId")
		}
		return client.BoardManagerMoveStage(ctx, saToken, workspaceID, sessionID, ref, wire)
	case "board_move_stage_bulk":
		// #1836: the bulk complete — {taskIds, toStage, evidenceUrl,
		// requestId} ride the body verbatim (the platform validates;
		// agentd re-models nothing).
		return client.BoardManagerMoveStageBulk(ctx, saToken, workspaceID, sessionID, wire)
	case "board_delete_stories":
		// #1836 sibling: the bulk delete — {taskIds, reconnect,
		// requestId} ride the body verbatim (the platform validates;
		// agentd re-models nothing).
		return client.BoardManagerDeleteTasksBulk(ctx, saToken, workspaceID, sessionID, wire)
	case "board_rearm_story":
		// #1832 WS3: the attempts-exhaustion re-pool.
		return client.BoardRearmTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), wire)
	case "board_depose_story":
		// S5 (the DEPOSED directive): depose a LAPSED claim, recording
		// the salvage pointer — {branch, pr, head, state, note,
		// requestId} ride the body verbatim (the platform validates the
		// guard and the pointer's non-emptiness; agentd re-models
		// nothing). storyId keys normalize to taskId above (the
		// rename's wire compatibility).
		return client.BoardDeposeTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), wire)
	case "board_pause_story":
		return client.BoardManagerTaskAction(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), "pause")
	case "board_resume_story":
		// The wire body carries rerun (the explicit re-run lever past the
		// merged-PR hold) beside requestId.
		return client.BoardResumeTask(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "taskId"), wire)
	case "board_import_plan":
		return client.BoardImportPlan(ctx, saToken, workspaceID, sessionID, boardRefArg(args, "projectId"), wire)
	default:
		return nil, fmt.Errorf("unknown board manager tool: %s", name)
	}
}
