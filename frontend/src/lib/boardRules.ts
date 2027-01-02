// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * boardRules — the Task Board's client-side rule mirrors (design 0067
 * §4.1/§4.8, issue #1702): stage vocabulary, the manager-surface view of
 * the engine's stage machine (pkg/board/stage.go), the OR4 pr:N anchor
 * form, and the 0066-shape did-you-mean suggestion helper.
 *
 * These mirrors are HINTS, never arbiters: every drag still calls the
 * server's move-stage endpoint and the engine's guard outcome (409 +
 * code) is rendered verbatim — the server is the single arbiter (§4.2);
 * a mirror drift shows up as an honest 409, not a client-side veto.
 *
 * Doctrine notes: (i) the error-code set below is BACKEND-DERIVED — it
 * comes from api/boardErrorCodes.json, the golden fixture the Go-side
 * parity test (api/internal/handlers/board_guard_codes_parity_test.go)
 * pins against a source-scan of pkg/board's emitted codes, so neither
 * side can drift alone; (ii) the OR4 client veto is deliberately
 * STRICTER than the engine (store.go's Sscanf accepts pr:01 and PR:12
 * passes as a free tag) — the client enforces the documented ruling
 * form; no invalid state is creatable, and the asymmetry is one-directional.
 */

// --- Stages (ruling R2's binding vocabulary) ----------------------------------
//
// 000050 (the seamless lease): `pending_input` is a FLAG on the row, not
// a stored stage — a flagged task keeps its real stage (the blocked
// thing lives where the work lives) and renders a badge; `failed` is the
// failure terminus (attempts exhaustion + the wedge verdict), the side
// column where escalated rows park pending a re-arm. The WIRE keeps the
// pending_input literal as the flag-op alias (filters and move-stage
// targets translate engine-side), so STAGE_PENDING_INPUT below remains
// the OP vocabulary, never a column.

export const STAGE_BACKLOG = "backlog";
export const STAGE_IN_PROGRESS = "in_progress";
export const STAGE_IN_REVIEW = "in_review";
export const STAGE_DONE = "done";
export const STAGE_FAILED = "failed";

/** The stored-stage vocabulary (what columns can hold). */
export const BOARD_STAGES = [
  STAGE_BACKLOG,
  STAGE_IN_PROGRESS,
  STAGE_IN_REVIEW,
  STAGE_DONE,
  STAGE_FAILED,
] as const;

export type BoardStage = (typeof BOARD_STAGES)[number];

/** The pending_input WIRE alias — the flag-op target for moves and the
 * flag filter literal (the engine maps both); never a rendered column. */
export const STAGE_PENDING_INPUT = "pending_input";

/** The four through-flow columns; Failed renders as the collapsible
 * side column (§4.8 "Kanban"; pending_input rows stay in their real
 * stage wearing the badge). */
export const MAIN_STAGES: BoardStage[] = [
  STAGE_BACKLOG,
  STAGE_IN_PROGRESS,
  STAGE_IN_REVIEW,
  STAGE_DONE,
];

export const SIDE_STAGES: BoardStage[] = [STAGE_FAILED];

export const STAGE_LABELS: Record<BoardStage, string> = {
  [STAGE_BACKLOG]: "Backlog",
  [STAGE_IN_PROGRESS]: "In Progress",
  [STAGE_IN_REVIEW]: "In Review",
  [STAGE_DONE]: "Done",
  [STAGE_FAILED]: "Failed",
};

// --- Stage personas (mirror pkg/board/persona.go + config.go) ------------------
//
// PERSONA_ELIGIBLE_STAGES mirrors pkg/board's personaEligibleStages:
// exactly the stages a LIVE CLAIM can exist in. backlog is the claim
// pool, done is terminal, and pending_input keeps its suspended
// worker — the server rejects a persona key on any other stage
// ("persona-eligible stages: in_progress, in_review"), so the client
// editor only offers these two.
export const PERSONA_ELIGIBLE_STAGES = [STAGE_IN_PROGRESS, STAGE_IN_REVIEW] as const;

export type PersonaEligibleStage = (typeof PERSONA_ELIGIBLE_STAGES)[number];

/** The persona the LEGACY config composition (reviewColumn=auto AND
 * autoAssignReviewer=true, no explicit stagePersonas.in_review)
 * renders — a verbatim mirror of pkg/board's DefaultReviewerPersona:
 * the ROLE REFERENCE to the built-in reviewer agent role (its slug).
 * The platform seeds that role at startup with the verdict-channel
 * charter as its system prompt; keep the slug byte-identical with the
 * Go source (go test TestDefaultReviewerPersona_FrontendMirror pins
 * the parity). */
export const DEFAULT_REVIEWER_PERSONA = "reviewer";

/** pending_origin (§4.1) — the health grouping's by-origin labels. */
export const PENDING_ORIGIN_LABELS: Record<string, string> = {
  worker: "Worker question",
  escalated: "Escalated (attempts cap)",
  dependency_abandoned: "Dependency abandoned",
  drift_review: "Drift review",
};

// --- The stage machine, manager-surface view ----------------------------------
//
// The engine's enumerated set (stage.go moveStageTx): in_progress →
// {in_review, done, pending_input-flag, failed}, in_review →
// {in_progress, done, pending_input-flag, failed}, a FLAGGED row →
// {backlog, in_progress} (the flag-op alias — the row's real stage never
// moved), failed → backlog (re-arm only). backlog rows leave via the
// engine's claim (task_start is the manual path), and from-stage
// in_progress writes additionally require the LIVE CLAIM TOKEN — which
// the REST manager surface never holds (§4.2: in-flight writes fail the
// token guard and snap back). So the UI's drag-affordance mirror for the
// owner omits unflagged in_progress sources; a raced/claimed drag still
// attempts and renders the engine's honest 409 (claim_token /
// stage_transition).

const MANAGER_DRAG_TRANSITIONS = new Set<string>([
  `${STAGE_IN_REVIEW}→${STAGE_IN_PROGRESS}`,
  `${STAGE_IN_REVIEW}→${STAGE_DONE}`,
  `${STAGE_IN_REVIEW}→${STAGE_FAILED}`,
  // The flag-op alias: TO pending_input parks an UNFLAGGED in_review
  // row (deliberate/drift-review park); FROM pending_input is the drag
  // key of a FLAGGED row (its exits clear the flag).
  `${STAGE_IN_REVIEW}→${STAGE_PENDING_INPUT}`,
  `${STAGE_PENDING_INPUT}→${STAGE_BACKLOG}`,
  `${STAGE_PENDING_INPUT}→${STAGE_IN_PROGRESS}`,
]);

/** stageDragKey is the drag source key for the affordance mirror: a
 * pending_input-FLAGGED task drags as the flag alias (its exits are the
 * flag-op pairs), everything else as its real stage. */
export function stageDragKey(task: { stage: string; pending_input?: boolean }): string {
  return task.pending_input ? STAGE_PENDING_INPUT : task.stage;
}

/** Whether the owner's drag affordance should offer from→to at all
 * (mirror of stage.go's legal map minus the token-guarded in_progress
 * sources — the engine remains the arbiter). */
export function isManagerDragAllowed(from: string, to: string): boolean {
  return MANAGER_DRAG_TRANSITIONS.has(`${from}→${to}`);
}

/** Dropping onto done engages the engine's Done guard (ruling R2: ALL
 * acceptance criteria met + evidence_url). The client mirrors it only to
 * pre-collect the evidence URL; the guard's 409 is still rendered
 * verbatim when it fires. */
export function doneReadiness(task: { acceptance_criteria?: Array<{ text: string; met: boolean }> | null }): {
  allMet: boolean;
  unmet: string[];
} {
  const criteria = task.acceptance_criteria ?? [];
  // The engine's vacuous-truth mirror (store.go criteriaAllMet): zero
  // criteria = all met; Done then needs only the evidence URL.
  const unmet = criteria.filter((c) => !c.met).map((c) => c.text);
  return { allMet: unmet.length === 0, unmet };
}

// --- Done column ordering (owner ask 2026-11-13) -------------------------------

/** The done-ness clock: stage_entered_at (when the row entered Done —
 * set by every stage write, engine-side) with updated_at as the degrade
 * fallback; 0 when neither parses (quiet rows) so sorts stay total. */
export function doneSortKey(task: { stage_entered_at?: string | null; updated_at?: string | null }): number {
  return Date.parse(task.stage_entered_at ?? "") || Date.parse(task.updated_at ?? "") || 0;
}

/** Newest-done first — the Done column's order pin (owner ask
 * 2026-11-13): the most recently completed stories render first, in
 * BOTH the capped inline preview and the show-all drawer. The server
 * list arrives created_at-asc (reads.go's ORDER BY), so the recency
 * order is applied view-side; short_id asc is the deterministic
 * tiebreak for equal/absent clocks. Pure: never mutates the input. */
export function sortDoneNewestFirst<T extends { stage_entered_at?: string | null; updated_at?: string | null; short_id: string }>(
  tasks: T[],
): T[] {
  return [...tasks].sort(
    (a, b) => doneSortKey(b) - doneSortKey(a) || a.short_id.localeCompare(b.short_id),
  );
}

// --- OR4: the pr:N PR-drift anchor (owner ruling OR4) --------------------------

/** The ONE PR-drift anchor form the reconciler's RC2 pass consumes
 * (explicit tag only — never free-text): ^pr:[1-9][0-9]*$ */
export const PR_ANCHOR_PATTERN = /^pr:[1-9][0-9]*$/;

/** Detects anything that LOOKS like a pr-anchor attempt (any case) so a
 * near-miss (pr:0, pr:01, PR:12, pr:x) is caught instead of silently
 * becoming a plain tag the engine ignores. */
const PR_ANCHOR_ATTEMPT = /^pr:/i;

export interface TagValidationError {
  tag: string;
  reason: string;
}

/** Validates the OR4 anchor form across a tag set (create/edit inputs).
 * Non-anchor tags pass untouched — tags are free-form vocabulary. */
export function validateBoardTags(tags: string[]): TagValidationError[] {
  const errors: TagValidationError[] = [];
  for (const tag of tags) {
    if (PR_ANCHOR_ATTEMPT.test(tag) && !PR_ANCHOR_PATTERN.test(tag)) {
      let reason: string;
      if (/[A-Z]/.test(tag)) {
        reason = "pr: anchors are lowercase `pr:<number>` (ruling OR4)";
      } else if (/^pr:0/.test(tag) || tag === "pr:0") {
        reason = "pr: anchors must be pr:<PR number> ≥ 1 — no zero (ruling OR4)";
      } else if (/^pr:\d+/.test(tag)) {
        reason = "pr: anchors carry no leading zeros (ruling OR4)";
      } else {
        reason = "pr: anchors must be pr:<PR number>, digits only (ruling OR4)";
      }
      errors.push({ tag, reason });
    }
  }
  return errors;
}

/** The anchor tag in a set, if present (for the card's PR chip). */
export function prAnchorOf(tags: string[] | undefined | null): string | undefined {
  return tags?.find((t) => PR_ANCHOR_PATTERN.test(t));
}

// --- Did-you-mean (design 0066 shape, client-side over loaded rows) ------------

/** Bounded Levenshtein (≤ max) — the 0066 editDistanceBounded shape:
 * early-exit rows past the bound so long ids stay cheap. */
function editDistanceBounded(a: string, b: string, max: number): number {
  if (Math.abs(a.length - b.length) > max) return max + 1;
  // fill(0) initializes every cell; the non-null assertions below are
  // structurally safe (indices always within bounds by the loops).
  const prev = new Array<number>(b.length + 1).fill(0);
  const cur = new Array<number>(b.length + 1).fill(0);
  for (let j = 0; j <= b.length; j++) prev[j] = j;
  for (let i = 1; i <= a.length; i++) {
    cur[0] = i;
    let rowMin = cur[0]!;
    const ac = a.charCodeAt(i - 1);
    for (let j = 1; j <= b.length; j++) {
      const cost = ac === b.charCodeAt(j - 1) ? 0 : 1;
      const v = Math.min(prev[j - 1]! + cost, prev[j]! + 1, cur[j - 1]! + 1);
      cur[j] = v;
      if (v < rowMin) rowMin = v;
    }
    if (rowMin > max) return max + 1;
    for (let j = 0; j <= b.length; j++) prev[j] = cur[j]!;
  }
  return prev[b.length]!;
}

/** Token-level bounded Levenshtein over "-"-split words — the #1831
 * phrase-id ranker unit (mirrors pkg/board's wordEditDistanceBounded:
 * a one-WORD drift is distance 1 however many characters differ). */
function wordDistanceBounded(a: string, b: string, max: number): number {
  const ta = a.toLowerCase().split("-");
  const tb = b.toLowerCase().split("-");
  if (Math.abs(ta.length - tb.length) > max) return max + 1;
  const prev = new Array<number>(ta.length + 1).fill(0);
  const cur = new Array<number>(ta.length + 1).fill(0);
  for (let j = 0; j <= ta.length; j++) prev[j] = j;
  for (let i = 1; i <= tb.length; i++) {
    cur[0] = i;
    let rowMin = cur[0]!;
    for (let j = 1; j <= ta.length; j++) {
      const cost = ta[j - 1] === tb[i - 1] ? 0 : 1;
      const v = Math.min(prev[j - 1]! + cost, prev[j]! + 1, cur[j - 1]! + 1);
      cur[j] = v;
      if (v < rowMin) rowMin = v;
    }
    if (rowMin > max) return max + 1;
    for (let j = 0; j <= ta.length; j++) prev[j] = cur[j]!;
  }
  return prev[ta.length]!;
}

/** The #1831 board-phrase shape: kind prefix + three word tokens +
 * optional counter rung (server's IsPhraseIDForm). */
const BOARD_PHRASE_ID = /^(prj|epc|tsk)-[a-z]+-[a-z]+-[a-z]+(-([2-9]|[1-9][0-9]+))?$/;

export function isBoardPhraseId(id: string): boolean {
  return BOARD_PHRASE_ID.test(id.trim().toLowerCase());
}

export interface Suggestible {
  shortId: string;
  title: string;
}

/** Top-N did-you-mean suggestions over short ids + titles (0066 shape:
 * distance ≤ 2, suggest-only, used on search misses and 404 renderings
 * alike). Case-insensitive on ids — resolution is too. */
export function suggestBoardItems<T extends Suggestible>(
  query: string,
  candidates: T[],
  limit = 3,
): T[] {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  const scored: Array<{ item: T; score: number }> = [];
  for (const c of candidates) {
    const id = c.shortId.toLowerCase();
    const title = c.title.toLowerCase();
    // #1831: a PHRASE-form id candidate scores the better of word
    // distance (one-word drift = 1, however many chars differ) and
    // character distance (within-word typos); legacy random ids and
    // titles keep the character ranker (word distance degenerates on
    // a single random token / free text).
    let idDist = editDistanceBounded(q, id, 2);
    if (isBoardPhraseId(c.shortId)) {
      idDist = Math.min(idDist, wordDistanceBounded(q, id, 2));
    }
    let best = Math.min(idDist, editDistanceBounded(q, title, 2));
    // Prefix hits are strong suggestions even past distance 2 (the
    // truncated-id case: "tsk-crimson-finch" → the full phrase id).
    if (id.startsWith(q) || title.startsWith(q)) best = Math.min(best, 1);
    if (best <= 2) scored.push({ item: c, score: best });
  }
  scored.sort((a, b) => a.score - b.score || a.item.shortId.localeCompare(b.item.shortId));
  return scored.slice(0, limit).map((s) => s.item);
}

// --- Guard codes + error shape (renderBoardError's client mirror) --------------

/** waiting_on codes for a ready-looking story the claim predicates
 * exclude structurally (2026-12-28): the badge label for each. The
 * server's waiting_detail carries the specifics. */
export const BOARD_WAITING_GATE_LABELS: Record<string, string> = {
  project_inactive: "waiting: project inactive",
  project_paused: "waiting: project paused",
  epic_draft: "waiting: epic draft",
  epic_paused: "waiting: epic paused",
  epic_inactive: "waiting: epic closed",
  cooldown: "waiting: retry cooldown",
  slot_cooldown: "waiting: slot cooldown",
};

export const BOARD_GUARD_MESSAGES: Record<string, string> = {
  stage_transition: "That stage move is not one the machine enumerates.",
  done_guard: "Done requires ALL acceptance criteria met + an evidence URL (ruling R2).",
  claim_token: "The story holds a live worker claim — stage writes need its claim token; the card snapped back.",
  // S5 (the DEPOSED directive): deposition targets lapsed claims only.
  // tsk-solvent-sunrise-verifies: the caller's token was taken by a platform reap.
  claim_reaped: "This claim was reaped by the platform (the story was re-queued); the next claim picks it up.",
  claim_live: "The claim is live and healthy — deposition refuses (the lease has not lapsed, or the worker shows life).",
  manager_surface_only: "Pending-input exits are human decisions (manager surfaces only).",
  workspace_binding: "The caller's workspace is not this project's target.",
  wrapup_endpoint: "Wrap-up review rows never enter the dependency graph.",
  epic_state: "The epic's state refuses this action.",
  project_state: "The project's state refuses this action.",
  authz: "You do not own this board.",
  validation: "A field failed the engine's validation (a required name/title, or a shape rule).",
  invalid_input: "Malformed arguments (a blank or oversized search query, or an unknown filter).",
  // #1747 additions: the pause lever, backpressure caps, graph limits.
  task_paused: "The story is paused — forward writes and claims wait for resume (#1747).",
  concurrency_limit: "The per-user or per-instance concurrent-claim cap is saturated; the story stays ready and retries.",
  graph_limit: "A DAG blast-radius cap was hit (edges per node, or stories per epic) — split the plan.",
  backpressure: "The workspace pod is under resource pressure; claiming pauses until it clears.",
  // DependencyError's codes (ruling R4a — the dependency-write 409 class
  // the server actually emits; GuardDependency is defined engine-side but
  // never returned, so it has no mirror here).
  cycle: "That dependency would create a cycle (ruling R4a).",
  cross_workspace: "Dependencies stay within one workspace (#1747).",
  self: "A story cannot depend on itself (ruling R4).",
  // #1837 P1b: the emission-corruption rejection class.
  text_rejected: "The text failed corruption checks (degenerate repetition or raw JSON splice artifacts) — regenerate the content (long text: use a file-backed field).",
  // Claim-wait lifecycle (migration 000060): ONE active event-wait per story.
  // Resume-time merged-PR hold: the story's recorded PR already merged.
  already_merged: "This story's recorded PR is already merged — it stays paused so no worker re-does landed work. Close it as done, or resume with rerun to dispatch anyway.",
  merge_state_unknown: "This story has a recorded PR whose merge state the board cannot check — it stays paused so no worker re-does work that may have landed. Close it as done if the PR merged, or resume with rerun to dispatch anyway.",
  wait_already_declared: "This story already carries an active event-wait — one per story; advance the row or clear the wait before declaring another.",
  // Design 0076 §4: the board-entity subscription admission guards (the
  // watch-edge surface — REST + MCP render them through the same
  // renderBoardError path as every other board guard).
  entity_terminal: "That entity is terminal (story done/failed, epic completed, project archived) — there is nothing left to watch.",
  subscription_cap: "More than 32 sessions already watch that entity — the storm backstop; unsubscribe one or watch a parent epic instead.",
  subscription_kind: "The entity kind is not one of task|epic|project (the wire enum) — the MCP tools also accept story, the story spelling.",
  subscriber_subtask: "Subtasks return synchronously to their parent and never take wake-up turns — a manager (not a subtask) watches the entity.",
};

import boardErrorCodesGolden from "../api/boardErrorCodes.json";

/** Every error code the backend can emit on the board surface — the
 * parity set BOARD_GUARD_MESSAGES must cover exactly. BACKEND-DERIVED
 * (r3): the golden fixture is the shared contract artifact — the Go-side
 * parity test (board_guard_codes_parity_test.go) pins it against a
 * source-scan of pkg/board's GuardError/DependencyError constructions,
 * and the vitest parity test pins this export (and the hint map) against
 * the same fixture. Neither side can drift alone. */
export const BOARD_ERROR_CODES: readonly string[] = boardErrorCodesGolden;

export interface DescribedBoardError {
  message: string;
  code?: string;
  suggestions: string[];
  hint?: string;
}

/** Renders a board ApiClientError body into display pieces: message,
 * guard code (409s carry one), and did-you-mean suggestions (404s carry
 * them). Suggestions are clickable chips that fill the invoking input. */
export function describeBoardError(err: {
  message?: string;
  status?: number;
  body?: { error?: string; code?: string; suggestions?: string[] };
}): DescribedBoardError {
  const body = err.body ?? {};
  const code = body.code;
  const suggestions = Array.isArray(body.suggestions) ? body.suggestions.filter((s) => typeof s === "string") : [];
  const hint = code ? BOARD_GUARD_MESSAGES[code] : undefined;
  return {
    message: body.error ?? err.message ?? "Board request failed",
    code,
    suggestions,
    ...(hint !== undefined ? { hint } : {}),
  };
}

// --- Priorities ----------------------------------------------------------------

