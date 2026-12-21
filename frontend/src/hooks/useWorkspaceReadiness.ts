import { useWorkspaceStatus } from "./useWorkspaces";

// Issue #2446 — the workspace-readiness source the selection flows
// consume. The deep-dive decision: NO new API surface is needed. The
// 503 body's `phase` (proxy_adapter_crosscutting.go:59 — the
// workspace-readiness gate every adapter-served selection route passes
// through) is already consumable PRE-EMPTIVELY: GET /workspaces/:id/status
// serves the same CRD phase, the user SSE stream's `workspace.phase`
// events invalidate that cache live (useUserEventStream.ts), and the
// status hook polls on a 3s cadence while the phase is transitioning.
// This hook is the single implementation of the readiness rule so every
// selection surface gates on the same vocabulary.

export interface WorkspaceReadiness {
  /**
   * The workspace's phase in the API's OWN vocabulary
   * (Pending/Creating/Active/Suspending/Suspended/Resuming/Terminating/
   * Terminated/Failed) — the same value the 503 body carries. Undefined
   * while the status read has not landed.
   */
  phase: string | undefined;
  /** The controller's own state text when it sets one (parks, progress). */
  message: string | undefined;
  /** True only when the phase is known to be Active. */
  ready: boolean;
  /**
   * True when selections that proxy into the workspace must be gated.
   * Deliberately FALSE while the status read is unknown (loading or
   * errored): gating on an unknown phase would strand selections behind
   * a slow or failed status read — the post-failure surfaces (the
   * banner, the 503's own retry semantics) remain the fallback for
   * genuinely failing workspaces. The gate fires only on a KNOWN
   * not-ready phase, which is exactly the boot/refresh window the 503
   * protects.
   */
  gateSelections: boolean;
}

export function useWorkspaceReadiness(workspaceId: string | undefined): WorkspaceReadiness {
  const { data: status, isLoading, isError } = useWorkspaceStatus(workspaceId);
  const phase = status?.phase;
  const ready = phase === "Active";
  return {
    phase,
    message: status?.message,
    ready,
    gateSelections: !!workspaceId && ((isLoading && !isError) || (phase !== undefined && !ready)),
  };
}
