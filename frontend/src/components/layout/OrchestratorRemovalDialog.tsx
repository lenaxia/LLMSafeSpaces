import * as Dialog from "@radix-ui/react-dialog";
import { useState } from "react";
import { Button } from "../ui/Button";
import type { SessionListItem } from "../../api/types";
import type { OrchestratorDecision } from "../../api/workspaces";

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** "delete" or "archive": what the user asked to do to the orchestrator. */
  action: "delete" | "archive";
  /** The orchestrator session being removed. */
  sessionId: string;
  /** The workspace's sessions; eligible successors are drawn from these. */
  sessions: SessionListItem[];
  onDecide: (decision: OrchestratorDecision) => void;
}

/**
 * OrchestratorRemovalDialog is the UI form of the API's 409
 * orchestrator_delete_needs_decision: the workspace orchestrator is never
 * deleted or archived without handing the role to another session or
 * starting a fresh orchestrator first.
 */
export function OrchestratorRemovalDialog({ open, onOpenChange, action, sessionId, sessions, onDecide }: Props) {
  const candidates = sessions.filter(
    (s) => s.id !== sessionId && !s.parentId && !s.archived && (!s.origin || s.origin === "manual" || s.origin === "api"),
  );
  const [successor, setSuccessor] = useState("");
  const verb = action === "delete" ? "Delete" : "Archive";

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 bg-black/40 z-50" />
        <Dialog.Content className="fixed left-1/2 top-1/2 z-50 w-[24rem] max-w-[calc(100vw-2rem)] -translate-x-1/2 -translate-y-1/2 rounded-md border border-border bg-background p-5 shadow-xl">
          <Dialog.Title className="text-sm font-semibold">This session is the workspace orchestrator</Dialog.Title>
          <Dialog.Description className="mt-2 text-xs text-muted-foreground">
            Every workspace keeps one orchestrator. Before you {action} it, choose who takes over.
          </Dialog.Description>
          <div className="mt-4 space-y-3">
            <div>
              <label htmlFor="orch-successor" className="text-xs font-medium">Hand the role to</label>
              <div className="mt-1 flex gap-2">
                <select
                  id="orch-successor"
                  className="flex-1 rounded border border-border bg-background px-2 py-1 text-xs"
                  value={successor}
                  onChange={(e) => setSuccessor(e.target.value)}
                >
                  <option value="">Choose a session…</option>
                  {candidates.map((s) => (
                    <option key={s.id} value={s.id}>{s.title || s.id}</option>
                  ))}
                </select>
                <Button size="sm" disabled={!successor} onClick={() => onDecide({ successor })}>
                  {verb}
                </Button>
              </div>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-xs">Or start a fresh orchestrator session</span>
              <Button size="sm" onClick={() => onDecide({ replace: "fresh" })}>
                Start fresh and {action}
              </Button>
            </div>
          </div>
          <div className="mt-4 flex justify-end">
            <Button variant="ghost" size="sm" onClick={() => onOpenChange(false)}>
              Cancel
            </Button>
          </div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
