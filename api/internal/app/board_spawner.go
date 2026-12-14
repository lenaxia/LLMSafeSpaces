// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// board_spawner.go — the production fresh-worker spawn (design 0067 §4.4,
// ruling R9): one fresh-charter session per claimed task, created through
// the SAME agentd node-execution seam the workflow engine uses
// ("spawn rides the existing session-creation seams … engine.go
// agent-node execution class" — the apiwf.HTTPAgentExecutor + pod
// activator pair). The charter prompt carries the task's description
// markdown + acceptance criteria + the claim token + short-ID addressing;
// the session id returned by agentd is stamped onto the task with the
// lease re-armed from stamp time (spawn latency never burns the worker's
// lease window).
//
// Lane 1 caveat (declared in the worklog): the dispatch turn's semantics
// are provisional until Lane 3 lands the agentd board_* tool registry —
// the engine treats the spawn as best-effort throughout (failure or a
// lost goroutine heals by ordinary lease lapse; nothing strands).

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	apiwf "github.com/lenaxia/llmsafespaces/api/internal/workflows"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/lenaxia/llmsafespaces/pkg/types"
	wf "github.com/lenaxia/llmsafespaces/pkg/workflows"
)

// boardCharterPrompt builds the fresh worker's charter (ruling R2: the
// description "seeds the worker charter"; criteria + addressing + token
// ride along). A claim carrying a Persona (the stage-persona
// claim-then-spawn mechanism) renders the ROLE preamble — one line
// naming the referenced agent role; the role's own system prompt (its
// model/tools/behavior, including the reviewer's verdict-channel
// charter) rides the dispatch itself (see boardSpawnRequest), never
// the charter: the board layer composes no behavior (owner ruling
// 2026-10-29, role-only). A persona-less claim renders the worker
// trailer's opening line (the wait-lifecycle block below the arm
// trailers is shared by both arms — see TestCharterPrompt_Renders-
// WaitLifecycle).
func boardCharterPrompt(c *board.Claim) string {
	var b strings.Builder
	stage := c.Stage
	if stage == "" {
		stage = board.StageInProgress
	}
	if c.Persona != nil {
		fmt.Fprintf(&b, "You are the '%s' agent role for task %s at stage %s (claim token: %s).\n\n",
			c.Persona.Label(), c.ShortID, stage, c.ClaimToken)
	} else {
		fmt.Fprintf(&b, "You are the worker for task %s (claim token: %s).\n\n", c.ShortID, c.ClaimToken)
	}
	if c.Task != nil {
		if c.Task.Description != "" {
			fmt.Fprintf(&b, "%s\n\n", c.Task.Description)
		}
		if len(c.Task.AcceptanceCriteria) > 0 {
			b.WriteString("Acceptance criteria (all must be met before done, with evidence):\n")
			for _, crit := range c.Task.AcceptanceCriteria {
				mark := " "
				if crit.Met {
					mark = "x"
				}
				fmt.Fprintf(&b, "  [%s] %s\n", mark, crit.Text)
			}
			b.WriteString("\n")
		}
	}
	// S5 (the DEPOSED directive): the salvage handoff rides the charter
	// — a claim after a deposed lapse inherits the recorded pointer
	// (branch/PR/state), never a cold restart. RenderSalvage returns ""
	// for a pointer-less claim: the charter stays byte-identical.
	if salvage := board.RenderSalvage(c.Salvage); salvage != "" {
		b.WriteString(salvage)
	}
	// #1832 item 5 (2/2): prior review verdicts ride the charter — the
	// iteration history after a fail-bounce (never a failure count).
	// #1959: the block is board.RenderVerdictChain — the SAME renderer
	// the bounce re-dispatch message uses, so the original implementer
	// sees byte-equivalent findings whether re-dispatched or replaced.
	b.WriteString(board.RenderVerdictChain(c.VerdictChain))
	// #1947 (probe 2, live evidence): a persona-bearing charter closes
	// on the PERSONA's outcome — never the implementer loop. The shipped
	// trailer ("Work the task to completion … move the task to in_review
	// when the work is done") rode the reviewer persona's charter too,
	// and the spawned reviewer executed the task's Round 1 and called
	// board_move_stage instead of recording its verdict. The task body
	// above is the persona's working context; the persona arm drops the
	// implementer loop (the wait-lifecycle block below is shared — it is
	// stage-agnostic discipline, not the implementer loop).
	if c.Persona != nil {
		fmt.Fprintf(&b, "Deliver the '%s' agent role's outcome for stage %s per the role's charter — the task\n", c.Persona.Label(), stage)
		b.WriteString("body is your working context, not an implementer loop to run. The claim token above\n")
		b.WriteString("authorizes your in-flight writes for this task only.\n")
	} else {
		b.WriteString("Work the task to completion: when the work is done, move the task to in_review with\n")
		b.WriteString("evidence. The claim token above authorizes your in-flight writes for this task only.\n")
	}
	// The wait lifecycle, taught at claim time (tsk-petite-seasoning-wiggles,
	// the teaching half): the nudge contract used to ride only the nudge
	// text, and workers ended turns at checkpoints ("report-then-stop")
	// while actionable work remained. Union with the engine half (2104,
	// typed waits): the wait-type table teaches board_wait — waitOn='user'
	// IS the pending_input flag-op with the question stated (move_stage
	// toStage=pending_input keeps working as the alias); waitOn='event'
	// parks the claim on the closed condition grammar (pr_merged/ci_green/
	// story_done). Both arms carry the same block — a persona worker
	// fails these rules exactly as an implementer does.
	b.WriteString("\nTURN BUDGET & WAITS: a turn is a unit of WORK, not progress. Do not end your turn while\n")
	b.WriteString("actionable next steps remain — turn-end is for completion, blockage, or a declared external\n")
	b.WriteString("wait, never a checkpoint or a 'natural pause point'. What you are waiting on decides the move:\n")
	b.WriteString("- waiting on a USER decision -> board_wait {waitOn: \"user\", waitReason: \"<the question>\"} —\n")
	b.WriteString("  the pending_input flag-op with the question stated (never for events);\n")
	b.WriteString("- waiting on an EVENT (CI run, review, PR) -> keep this turn alive with a bounded watch\n")
	b.WriteString("  (gh pr checks --watch, cap ~12 min) OR board_wait {waitOn: \"event\", condition: \"pr_merged(<pr>)\"}\n")
	b.WriteString("  (pr_merged/ci_green take a PR number; story_done takes a tsk-… short id)\n")
	b.WriteString("  declaring the event-wait, then end the turn;\n")
	b.WriteString("- nothing to wait on -> keep working.\n")
	b.WriteString("Report as you go (what was done, the artifact URL, what is next); stopping after the report\n")
	b.WriteString("while work remains is the anti-pattern. If a BOARD LEASE NUDGE message arrives, call\n")
	b.WriteString("board_heartbeat ONCE, FIRST — then continue working, advance the stage, or declare failure\n")
	b.WriteString("with reason. Never speculate about heartbeats: they answer nudges only; there is no periodic\n")
	b.WriteString("heartbeat.\n")
	// #2046 R5 — the directive contract (what halt/resume mean for an
	// in-flight charter): turn-boundary control messages, never aborts.
	// The sentinel (lsp:agent-message-v1, mode board-directive) makes
	// them machine-detectable; the prose below is the whole worker-side
	// obligation.
	b.WriteString("\nBOARD DIRECTIVES (halt/resume): the orchestrator may pause or resume your task. A\n")
	b.WriteString("BOARD PAUSE DIRECTIVE means: finish your current thought, then STOP and wait — your claim\n")
	b.WriteString("and lease stay yours while paused, but forward stage-writes refuse (409 task_paused) until a\n")
	b.WriteString("BOARD RESUME DIRECTIVE arrives; on resume, continue where you stopped (if your claim lapsed\n")
	b.WriteString("while paused, your next write returns 409 claim_token — re-read the task with board_read).\n")
	b.WriteString("A directive is a turn-boundary message, never an abort: never restart, never re-claim, never\n")
	b.WriteString("treat it as a failure of your work.\n")
	return b.String()
}

// boardRunID derives the workflow-agent RunID for a claim's dispatch.
// #1957: EVERY episode must be unique — agentd's workflow-agent mux keys
// charter delivery on the (workflow, run) pair and silently drops a
// re-used key, so a plain worker re-claim (bounce, cooldown re-arm,
// lapse re-feed) whose RunID is the bare task id spawns a session whose
// charter is never delivered (the live stillborn class: zero tokens,
// 15-min lease churn). The persona arm always suffixed; the worker arm
// now does too.
func boardRunID(c *board.Claim) string {
	stageTag := c.Stage
	if stageTag == "" || stageTag == board.StageInProgress {
		stageTag = "w"
	}
	// The claim token is minted fresh per episode — uniqueness by
	// construction, no clock resolution dependence (a wall-clock
	// suffix collides for same-second re-claims; the pin catches it).
	if c.ClaimToken != "" {
		return fmt.Sprintf("%s-%s-%s", c.TaskID, stageTag, c.ClaimToken)
	}
	return fmt.Sprintf("%s-%s-%d", c.TaskID, stageTag, time.Now().UnixNano())
}

// boardSpawnRequest builds the dispatch the spawner wires into
// executor.Execute — extracted so the regression site itself (#1957:
// the RunID reaching the wire) is pinnable without the k8s/HTTP seams.
// The RunID has NO parameter: it derives from boardRunID(c) here;
// a bare-task-id re-inline anywhere in the dispatch path reds the
// dispatch pin (TestBoardSpawner_DispatchCarriesEpisodeRunID).
//
// Owner ruling 2026-10-29 (role-only): a persona IS its role
// reference, and spec["agent"] = <role> is the ONLY persona dispatch
// shape (the opencode agentID — the same seam the workflow engine's
// routine fires use, engine.go's spec["agent"]=trigger.Agent). The
// referenced agent role is the single source of truth for the spawned
// worker's model, tool surface, and system prompt; the charter prompt
// is the board's layered context and composes no behavior. A claim
// with no resolvable role (persona-less, or the defensive empty-role
// shape) dispatches with NO agent key — byte-identical to pre-persona.
func boardSpawnRequest(c *board.Claim) *apiwf.NodeExecRequest {
	spec := map[string]any{
		"prompt":  boardCharterPrompt(c),
		"session": "new", // fresh-charter, preserved: the worker's session outlives the dispatch turn (R9)
	}
	if c.Persona != nil && c.Persona.RoleID != "" {
		spec["agent"] = c.Persona.RoleID
	}
	// The model key (design 0077 §5.1 step 2): the claim's RESOLVED ref
	// rides the dispatch in the one persisted-selection encoding — the
	// qualified "provider/model" string; a bare-flat ref (the §6
	// unreadable-catalog optimistic arm) rides VERBATIM. Absent model ⇒
	// NO key: the spec stays byte-identical to today (the Persona
	// nullability discipline). The apply happens agentd-side BEFORE the
	// charter (§5.1 step 4); a refusal fails the spawn (the step-5 arm
	// below — never a model-less retry).
	if c.Model != nil {
		spec["model"] = c.Model.String()
	}
	specJSON, _ := json.Marshal(spec)
	return &apiwf.NodeExecRequest{
		NodeID: "board-worker", NodeType: "agent",
		WorkflowID: "board:" + c.ProjectID, RunID: boardRunID(c),
		Spec: specJSON, Timeout: "30m",
	}
}

// boardSpawnRequestPersonalessRetry builds the DEGRADED re-dispatch for
// a spawn the pod rejected with agentd's A8 agent_not_found (the
// referenced role never materialized in that pod's opencode registry —
// a role created after the pod's bootstrap, or a stale tmpfs). The
// claim renders PERSONA-LESS (the charter's persona arm and the
// agent key both drop — byte-identical to a pre-persona spawn), and
// the RunID carries a fresh "-np" suffix: #1957's mux keys charter
// delivery on the (workflow, run) pair and silently DROPS a re-used
// key, so the degraded dispatch must never re-use the rejected
// episode's RunID. One-shot by construction — the degraded spec
// carries no agent key, so it cannot agent_not_found again.
func boardSpawnRequestPersonalessRetry(c *board.Claim) *apiwf.NodeExecRequest {
	degraded := *c
	degraded.Persona = nil
	req := boardSpawnRequest(&degraded)
	req.RunID += "-np"
	return req
}

// newBoardSpawner builds the production spawn seam: resolve the target
// workspace's pod, dispatch a fresh-session charter through the agentd
// user mux, and return the minted session id.
// The spawn seam as interfaces (#1957 r4): the production concretes
// (apiwf.K8sWorkspaceActivator, apiwf.HTTPAgentExecutor) satisfy both —
// the constructor's callers are unchanged — while the dispatch closure
// itself becomes pinnable end-to-end with fakes (the reviewer's bypass
// mutation: re-inlining a bare-task-id RunID in the closure must RED).
type spawnActivator interface {
	EnsureActive(ctx context.Context, workspaceID string, timeout time.Duration) (string, error)
}

type spawnDispatcher interface {
	Execute(ctx context.Context, workspaceID, podIP string, req *apiwf.NodeExecRequest) (*apiwf.NodeExecResponse, error)
}

// spawnOriginRecorder is the #1966 narrow seam the spawner marks
// through — the same two verbs as apiwf.SessionOriginStore (satisfied
// structurally by the workflows store). Nil ⇒ marking skipped.
type spawnOriginRecorder interface {
	RecordSessionOrigin(ctx context.Context, row *wf.SessionOriginRow) error
	DeleteSessionOrigin(ctx context.Context, sessionID string) error
}

func newBoardSpawner(activator spawnActivator, executor spawnDispatcher, origins spawnOriginRecorder, retain func(ctx context.Context, workspaceID, podIP, keepSessionID string)) board.WorkerSpawner {
	return func(ctx context.Context, c *board.Claim) (string, error) {
		if c.WorkspaceID == "" {
			return "", fmt.Errorf("board: spawn: claim carries no workspace (task %s)", c.TaskID)
		}
		podIP, err := activator.EnsureActive(ctx, c.WorkspaceID, 2*time.Minute)
		if err != nil {
			return "", fmt.Errorf("board: spawn: activate workspace %s: %w", c.WorkspaceID, err)
		}
		// #1957: boardSpawnRequest derives the RunID via boardRunID
		// internally; drift here (bypassing the builder) reds
		// TestBoardSpawner_DispatchCarriesEpisodeRunID.
		resp, err := executor.Execute(ctx, c.WorkspaceID, podIP, boardSpawnRequest(c))
		if err != nil {
			return "", fmt.Errorf("board: spawn dispatch: %w", err)
		}
		// Model pre-flight refusal (tsk-cloven-loggia-thirsts + its
		// design-review refinement): agentd's model gate refused the
		// dispatch BEFORE the session create — either the pod's model leg
		// does not route (a configured model selection failed to resolve
		// against the harness catalog the config writer rendered, or
		// failed to land at the last materialize, per the
		// model-resolution marker) or the harness IMAGE's live catalog
		// does not serve the resolved id (an image bump that dropped it —
		// the last render is stale; validating against the render alone
		// would false-green). Refuse the spawn with the typed error: the
		// board dresses the story's wait_reason and classifies the
		// failed-fire episode spawn_refused, instead of minting a
		// born-doomed session that runs model-blind on the harness default
		// and burns lease episodes to the failure terminus. NO degrade
		// arm — a model problem is not persona-shaped; re-dispatching
		// into the same refusal would churn identically. The refusal
		// rides the envelope's detail verbatim (the unresolvable id, the
		// render-vs-image disagreement, the available set) so the story
		// names what to fix.
		if resp.SessionID == "" && agentd.IsModelRefusalCode(resp.ErrorCode) {
			return "", &board.SpawnRefusedError{
				Code:   resp.ErrorCode,
				Detail: resp.Detail,
			}
		}
		// The model contract (design 0077 §5.1 step 5): a model_apply_failed
		// response FAILS the spawn — NO model-less retry (unlike the A8
		// persona degrade above, a model fallback is a silent contract
		// break: a worker on the wrong model violates the story's
		// contract). The episode fails and the ladder re-drives; the
		// session the harness minted before the refusal is never stamped
		// as the assignee. The check precedes the A8 arm AND the
		// session-less check: the envelope reports the preserved
		// session's id (#1470), and the refusal — not the id — is the
		// verdict.
		if resp.ErrorCode == agentd.ErrorCodeModelApplyFailed {
			return "", fmt.Errorf("board: spawn: agentd refused the model apply (errorCode=%s detail=%s) — the story's model is the contract, no model-less retry",
				resp.ErrorCode, resp.Detail)
		}
		// A8 degrade (owner ruling posture: never a silently role-less
		// worker): the pod's opencode registry lacks the referenced
		// role's agent (stale bootstrap — the role vocabulary is
		// delivered at pod boot), and agentd's pre-validation refused
		// the dispatch instead of letting opencode silently fall back
		// to the build agent. Degrade ONCE to the persona-less
		// dispatch (warn-logged; the stored ref stays visible in the
		// config view; the next pod bootstrap materializes the role
		// and the next episode heals). Without this the episode would
		// churn: re-arm re-claims, re-resolves the persona api-side
		// (the role exists there), and re-dispatches into the same
		// rejection forever — the reviewerless-review trap.
		if resp.SessionID == "" && resp.ErrorCode == agentd.ErrorCodeAgentNotFound && c.Persona != nil {
			slog.WarnContext(ctx, "board: spawn: role agent not materialized in the workspace pod (A8 agent_not_found) — degrading to a persona-less dispatch",
				"workspaceID", c.WorkspaceID, "taskId", c.TaskID, "roleId", c.Persona.RoleID, "detail", resp.Detail)
			resp, err = executor.Execute(ctx, c.WorkspaceID, podIP, boardSpawnRequestPersonalessRetry(c))
			if err != nil {
				return "", fmt.Errorf("board: spawn dispatch: %w", err)
			}
		}
		if resp.SessionID == "" {
			return "", fmt.Errorf("board: spawn: agentd returned no session id (errorCode=%s detail=%s)",
				resp.ErrorCode, resp.Detail)
		}
		// #1966: stamp the worker-class origin mark so the sidebar's
		// Workers folder can classify this session (presentation-only
		// grouping). The #1915 best-effort discipline: a failed write
		// logs and the spawn still succeeds — the mark feeds display,
		// not the spawn's outcome. kind='session': the worker session
		// survives its dispatch (R9) and must never be reap-admitted
		// as a carrier.
		if origins != nil {
			title := c.ShortID
			if title == "" {
				title = c.TaskID
			}
			if err := origins.RecordSessionOrigin(ctx, &wf.SessionOriginRow{
				SessionID:   resp.SessionID,
				WorkspaceID: c.WorkspaceID,
				Origin:      types.SessionOriginWorker,
				Kind:        types.SessionOriginKindSession,
				Title:       title,
				CreatedAt:   time.Now().UTC(),
			}); err != nil {
				slog.ErrorContext(ctx, "board: spawn: failed to record worker origin mark",
					"error", err.Error(), "workspaceID", c.WorkspaceID, "sessionId", resp.SessionID, "taskId", c.TaskID)
			}
		}
		// #1966 owner ruling: enforce the worker-session hard cap after
		// the create (on-create prune of the tail). Detached — the
		// retention deletes never block or fail the spawn; the podIP is
		// this spawn's own activation (the delete leg runs against a
		// warm target), and keepSessionID shields the just-created
		// worker (with the grace floor as the second guard).
		if retain != nil {
			go func(workspaceID, podIP, keep string) {
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
				defer cancel()
				retain(rctx, workspaceID, podIP, keep)
			}(c.WorkspaceID, podIP, resp.SessionID)
		}
		return resp.SessionID, nil
	}
}

// The stage-persona claim-then-spawn mechanism (owner directive
// 2026-10-24) absorbed the auto-assigned reviewer's dedicated dispatch
// (#1832 item 5, part 2 — newReviewAssigner/reviewerCharterPrompt): a
// persona-bearing stage entry now rides the SAME spawner above with a
// Persona-carrying Claim (see boardCharterPrompt). The default
// reviewer composition is the seeded built-in `reviewer` platform
// agent role (board.DefaultReviewerRoleSlug — its system prompt
// carries the verdict-channel charter; the api seeds it at startup),
// and an org/user override points in_review at their own role: either
// way the BEHAVIOR lives in the referenced role (materialized into
// the workspace pod's opencode registry at bootstrap), never in the
// board layer.
