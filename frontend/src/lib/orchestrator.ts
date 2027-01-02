import type { WorkspaceOrchestrator } from "../api/workspaces";

/** The 409 code the API answers when the orchestrator is removed without a decision. */
export const ORCHESTRATOR_NEEDS_DECISION = "orchestrator_delete_needs_decision";


/** True when a session id (short or harness) is the workspace orchestrator. */
export function isOrchestratorSession(o: WorkspaceOrchestrator | undefined, sessionId: string): boolean {
  return !!o && o.state === "set" && (o.sessionId === sessionId || (!!o.shortId && o.shortId === sessionId));
}
