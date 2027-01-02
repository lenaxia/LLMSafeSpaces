import { cn } from "../../lib/utils";

interface WorkspaceReadinessIndicatorProps {
  /**
   * The workspace phase in the API's OWN vocabulary — the same value the
   * 503 body carries (proxy_adapter_crosscutting.go:60). Undefined or
   * "Active" renders nothing: the indicator exists for the not-ready
   * windows (booting / refreshing / suspended / failed), pre-emptively —
   * never only after a failure (#2446).
   */
  phase?: string;
  /** The controller's own state text when it sets one. */
  message?: string;
  className?: string;
}

/**
 * WorkspaceReadinessIndicator (#2446) — the first-class readiness signal
 * rendered WHERE SELECTIONS HAPPEN, before any attempt: the API's own
 * `phase` vocabulary (Pending / Creating / Resuming / Suspending /
 * Suspended / Failed / Terminating / Terminated), so a selection made
 * during a not-ready window meets the reason before it fires — not only
 * as an error banner after one fails.
 *
 * Pure presentational: no queries, no providers — safe inside every
 * picker. Callers supply the phase from the shared readiness source
 * (useWorkspaceReadiness, or the parent's status read — the same cache).
 */
export function WorkspaceReadinessIndicator({ phase, message, className }: WorkspaceReadinessIndicatorProps) {
  if (!phase || phase === "Active") return null;
  return (
    <div
      role="status"
      data-testid="workspace-readiness-indicator"
      data-phase={phase}
      aria-label={`Workspace is ${phase} — selections wait until it is ready`}
      className={cn("flex items-center gap-1.5 text-xs text-muted-foreground", className)}
    >
      <span
        className="h-1.5 w-1.5 flex-shrink-0 rounded-full bg-yellow-500 motion-safe:animate-pulse"
        aria-hidden="true"
      />
      <span className="font-medium" data-testid="workspace-readiness-phase">
        {phase}
      </span>
      {message ? <span className="truncate text-muted-foreground/80">— {message}</span> : null}
    </div>
  );
}
