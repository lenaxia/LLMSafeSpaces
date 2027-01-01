import { useState } from "react";
import { inputApi } from "../../api/input";
import type { InputRequest } from "../../api/types";
import { useOptionalToast } from "../../providers/ToastProvider";
import { ALREADY_ANSWERED_NOTICE, closedAskNotice, isAlreadyAnswered } from "./inputOutcome";
import { WorkspaceReadinessIndicator } from "../workspace/WorkspaceReadinessIndicator";
import { AgentPrompt } from "./AgentPrompt";

interface PermissionPromptProps {
  workspaceId: string;
  request: InputRequest & { whileAway?: boolean };
  onResolved: () => void;
  /**
   * #2446 — the workspace phase in the API's own vocabulary, supplied by
   * the parent (ChatPage's status query). While the workspace is not
   * ready the replies are NOT allowed (the owner's gating arm): the
   * buttons are gated with the reason visible — never a doomed 503 with
   * only a post-failure error. Undefined keeps the legacy ungated
   * behavior for any caller that does not track phase.
   */
  workspacePhase?: string;
}

const PERMISSION_LABELS: Record<string, string> = {
  shell: "Run shell command",
  write: "Write file",
  edit: "Edit file",
  read: "Read file",
};

function formatPermission(p: string): string {
  return PERMISSION_LABELS[p] ?? p.charAt(0).toUpperCase() + p.slice(1);
}

export function PermissionPrompt({ workspaceId, request, onResolved, workspacePhase }: PermissionPromptProps) {
  const [submitting, setSubmitting] = useState(false);
  const [showFeedback, setShowFeedback] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [error, setError] = useState<string | null>(null);
  const gated = !!workspacePhase && workspacePhase !== "Active";
  const toast = useOptionalToast();

  // tsk-valiant-papaya-rushes: an already-answered or gone ask closes the
  // card with a notice instead of leaving a card that does nothing.
  const closeWith = (notice: string) => {
    toast?.toast(notice);
    onResolved();
  };

  const handleReply = async (reply: "once" | "always" | "reject") => {
    if (gated) return;
    if (reply === "reject" && !showFeedback) {
      setShowFeedback(true);
      return;
    }
    setSubmitting(true);
    setError(null);
    try {
      const message = reply === "reject" && feedback.trim() ? feedback.trim() : undefined;
      const result = await inputApi.permissionReply(workspaceId, request.id, reply, message);
      if (isAlreadyAnswered(result)) {
        closeWith(ALREADY_ANSWERED_NOTICE);
        return;
      }
      onResolved();
    } catch (e) {
      const notice = closedAskNotice(e, "request");
      if (notice) {
        closeWith(notice);
        return;
      }
      setError(e instanceof Error ? e.message : "Failed to respond");
    } finally {
      // #1365: reset on BOTH outcomes. On success the component usually
      // unmounts (onResolved removes it), but when removal misses (a
      // whileAway re-presentation or a fold that never drops the input)
      // the mounted instance must not stay button-dead forever — that
      // was the "it wouldn't let me click" experience.
      setSubmitting(false);
    }
  };

  return (
    <AgentPrompt
      variant="permission"
      title={request.whileAway ? "While you were away, the agent asked" : undefined}
    >
      {request.whileAway && (
        <div className="text-xs text-muted-foreground mb-2">
          This request already ended without permission. Your decision lands in the conversation as guidance for future turns.
        </div>
      )}
      <div className="text-sm mb-1">
        The agent wants to: <strong>{formatPermission(request.permission ?? "")}</strong>
      </div>
      {(request.patterns ?? []).length > 0 && (
        <div className="text-sm mb-3">
          <span className="text-muted-foreground">On: </span>
          {(request.patterns ?? []).map((p, i) => (
            <code key={i} className="bg-gray-100 dark:bg-gray-800 px-1 rounded text-xs mr-1">{p}</code>
          ))}
        </div>
      )}

      {error && <div className="text-red-600 text-sm mb-2">{error}</div>}

      {/* #2446: the readiness gate's reason visible — the phase renders
          pre-emptively (before any attempt), never only after a failure. */}
      {gated && (
        <div className="mb-2">
          <WorkspaceReadinessIndicator phase={workspacePhase} />
          <p className="mt-0.5 text-xs text-muted-foreground">
            Permission replies unlock when the workspace is ready.
          </p>
        </div>
      )}

      {showFeedback && (
        <input
          type="text"
          placeholder="Feedback (optional)"
          value={feedback}
          onChange={(e) => setFeedback(e.target.value)}
          disabled={submitting}
          className="w-full px-2 py-1 text-sm border rounded bg-white dark:bg-gray-800 border-gray-300 dark:border-gray-600 mb-2"
          aria-label="Feedback"
          autoFocus
        />
      )}

      <div className="flex gap-2">
        <button onClick={() => handleReply("once")} disabled={submitting || gated} className="px-3 py-1.5 text-sm rounded border border-green-500 text-green-700 dark:text-green-400 hover:bg-green-50 dark:hover:bg-green-950">
          Allow once
        </button>
        <button onClick={() => handleReply("always")} disabled={submitting || gated} className="px-3 py-1.5 text-sm rounded bg-green-600 text-white hover:bg-green-700">
          Allow always
        </button>
        <button onClick={() => handleReply("reject")} disabled={submitting || gated} className="px-3 py-1.5 text-sm rounded border border-red-500 text-red-700 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-950">
          {showFeedback ? "Confirm deny" : "Deny"}
        </button>
      </div>
    </AgentPrompt>
  );
}
