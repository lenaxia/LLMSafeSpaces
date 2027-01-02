// LLMSafeSpaces origin-injection plugin (issue #1465, extended #1627;
// ported to the opencode 2.x plugin API at the 2.4.5 re-advance, #2255).
//
// Runs INSIDE opencode as a first-party platform plugin and stamps the
// calling session's ID onto the llmsafespaces MCP tools' outgoing
// arguments, so agentd can attribute inter-session messages and scope
// session_metadata to the calling session without the model ever
// supplying (or seeing) a session parameter.
//
// Mechanism, per generation (the artifact ships as a plugin DIRECTORY
// since the 2.4.5 pin — opencode 2.x loads directory entries only;
// 1.18.x loaded file entries):
//
//   - opencode 2.x (the pinned generation): the default export is a
//     Plugin.define definition with an `id` and `setup(ctx)`; the hook
//     is registered through the context — `ctx.tool.hook(
//     "execute.before", event => …)` — and the ONE mutable event
//     carries the tool call: event.tool (the qualified name),
//     event.sessionID (the calling session), and event.input (the
//     exact arguments object the tool will receive — by reference,
//     before the MCP call is made; mutating it reaches the wire).
//     "@opencode/plugin" is the HOST-provided module (the loader
//     intercepts the import; no node_modules, no install — the same
//     file:// in-place posture as 1.x).
//   - opencode 1.x (the mixed-fleet rollback floor): the same default
//     export carries a V1 `server()` arm returning the 1.x hooks
//     object — "tool.execute.before" invoked with (input, output)
//     where output.args is the arguments object. Upstream's own V1
//     migration guide documents this dual shape
//     (opencode.ai/docs/build/plugins/migrate-v1: "A plugin can
//     support V1 and V2 from the same package entrypoint"); a 2.x host
//     reads id+setup and ignores server(), a V1 host calls server().
//
// Contract rules (both arms, verbatim):
//   - UNCONDITIONAL overwrite: lsp_injected_session (the platform
//     namespace key agentd labels mode "injected" from) is always SET
//     from the calling session's ID, never read — a model-supplied
//     value can never survive a working plugin.
//   - Defensive no-op on any shape mismatch: if the hook surface
//     changes in a future harness, this hook does nothing and agentd
//     REFUSES the send ("no origin: the platform could not inject
//     your session ID — degraded pod") — #1849: there is no
//     self-declared fallback anymore, so drift is loud, never a
//     silent downgrade to an unattested origin.
//   - Never throws: a broken plugin must not break the host tool call.
//
// Delivery vehicle (overlay image vs controller volume) is decided
// platform-side; this directory is the single source of the plugin
// logic (index.js is the 2.x loader's default entry name for a
// directory without package.json).

import { Plugin } from "@opencode/plugin"

/** The qualified tool names the harness registers for the platform MCP
 *  server's tools (server "llmsafespaces" + "_" + tool). send_message
 *  carries the origin for attribution (#1465); session_metadata,
 *  delete_session, and the delete bulk (#1836) carry the CALLING
 *  session for the current-session default and the self-delete guard
 *  (#1627). The 21 board MANAGER
 *  tools carry the calling session's identity the same way — AUDIT
 *  ATTRIBUTION ONLY, never a gate (the #1747 §5 manager grant is
 *  repealed, ruling 2026-10-27 / tsk-copper-refectory-generates):
 *  the seam stamps it into the audit actor, and injection OVERWRITES
 *  any model-supplied copy. The session idle-subscription trio (design
 *  /workspace/reports/session-subscription-design.md §5) carries the
 *  caller as the SUBSCRIBER identity (#1849 posture — agentd refuses
 *  an unattested origin), and create_session carries it for the
 *  optional subscribe flag's caller→child watch edge. board_move_stage
 *  and board_record_verdict (#2061/#2064 story 1) carry it additionally
 *  as the ADVANCE-STAMP key: agentd's MCP choke point derives the board
 *  turn-end advance flag from lsp_injected_session — same
 *  audit-attribution posture, a second consumer. Kept in
 *  lockstep with the agentd registry by
 *  TestMCPBoard_ManagerInjectionSupply (both directions). */
const INJECTED_SESSION_TOOLS = new Set([
  "llmsafespaces_send_message",
  "llmsafespaces_session_metadata",
  "llmsafespaces_delete_session",
  "llmsafespaces_session_delete_bulk",
  "llmsafespaces_session_get_orchestrator",
  "llmsafespaces_session_set_orchestrator",
  "llmsafespaces_subscribe_session",
  "llmsafespaces_unsubscribe_session",
  "llmsafespaces_list_subscriptions",
  "llmsafespaces_create_session",
  "llmsafespaces_board_create_project",
  "llmsafespaces_board_update_project",
  "llmsafespaces_board_adopt_project",
  "llmsafespaces_board_project_archive",
  "llmsafespaces_board_project_unarchive",
  "llmsafespaces_board_project_pause",
  "llmsafespaces_board_project_resume",
  "llmsafespaces_board_create_epic",
  "llmsafespaces_board_update_epic",
  "llmsafespaces_board_epic_activate",
  "llmsafespaces_board_epic_pause",
  "llmsafespaces_board_epic_archive",
  "llmsafespaces_board_epic_unarchive",
  "llmsafespaces_board_delete_epic",
  "llmsafespaces_board_ack_epic_wrapup",
  "llmsafespaces_board_create_story",
  "llmsafespaces_board_update_story",
  "llmsafespaces_board_add_dependency",
  "llmsafespaces_board_remove_dependency",
  "llmsafespaces_board_delete_story",
  "llmsafespaces_board_move_stage",
  "llmsafespaces_board_move_stage_bulk",
  "llmsafespaces_board_delete_stories",
  "llmsafespaces_board_get_config",
  "llmsafespaces_board_set_config",
  "llmsafespaces_board_pause_story",
  "llmsafespaces_board_resume_story",
  "llmsafespaces_board_rearm_story",
  "llmsafespaces_board_depose_story",
  "llmsafespaces_board_record_verdict",
  "llmsafespaces_board_wait",
  "llmsafespaces_board_import_plan",
  // #2420 item 6: the refresh tool's pending-turn hint needs the
  // calling session's identity at decision time (the marker's anchor
  // for the boot-time resume-replay) — same provenance posture as the
  // rest of the set.
  "llmsafespaces_refresh_workspace",
  "llmsafespaces_board_list",
  "llmsafespaces_board_list_projects",
  "llmsafespaces_board_health",
  "llmsafespaces_board_validate_file",
  "llmsafespaces_subscribe_board",
  "llmsafespaces_unsubscribe_board",
])

/** injectSession stamps the platform namespace key onto the mutable
 *  arguments object — one implementation, both generations' arms. */
function injectSession(args, sessionID) {
  try {
    if (!args || typeof args !== "object") return
    // lsp_injected_session is the PLATFORM namespace: the sole
    // origin source (#1849 — from_session_id is gone), injected
    // unconditionally so a model-supplied copy can never survive;
    // agentd labels the mode "injected" from this key alone.
    args.lsp_injected_session = sessionID
  } catch {
    // never break the host tool call
  }
}

export default {
  ...Plugin.define({
    id: "llmsafespaces-origin",
    async setup(ctx) {
      await ctx.tool.hook("execute.before", (event) => {
        try {
          if (!event || !INJECTED_SESSION_TOOLS.has(event.tool)) return
          if (typeof event.sessionID !== "string" || event.sessionID === "") return
          injectSession(event.input, event.sessionID)
        } catch {
          // never break the host tool call
        }
      })
    },
  }),

  // The V1 arm (the mixed-fleet rollback floor's loader): the
  // historical 1.x hooks object, byte-equivalent semantics.
  async server() {
    return {
      "tool.execute.before": async (input, output) => {
        try {
          if (!input || !INJECTED_SESSION_TOOLS.has(input.tool)) return
          if (typeof input.sessionID !== "string" || input.sessionID === "") return
          if (!output || typeof output !== "object") return
          injectSession(output.args, input.sessionID)
        } catch {
          // never break the host tool call
        }
      },
    }
  },
}
