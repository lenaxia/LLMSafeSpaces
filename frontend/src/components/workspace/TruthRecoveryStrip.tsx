// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { XCircle } from "lucide-react";

// TruthRecoveryStrip — the truth-plane recovery indication (the
// 2026-12-20 storm's owner directive: taking time to recover is fine,
// SILENCE is not). When the workspace's session-state truth plane is
// draining its boot re-derivation backlog (the presence plane
// publishing UNKNOWN while the registry converges), the sessions'
// badges render their hold state and the user has no idea why. This
// strip says it plainly: the workspace is recovering from a fault, the
// session states are syncing, and N sessions are still draining.
//
// Presentation-only: the component renders NOTHING when the workspace
// is not recovering (the #1686 lesson — a permanent line trains users
// to ignore the safety banner). ChatPage feeds it the same list
// fetch's headers (X-Workspace-Truth-Recovering /
// X-Workspace-Truth-Unknown-Fresh — additive response headers, the
// array contract preserved). The API counts only rows inside a bounded
// re-derivation window (unknown since < 15 minutes), so one long-lived
// unknown session never holds this strip on (tsk-windy-magnet-pearls).
interface Props {
  recovering?: boolean;
  unknownFresh?: number;
}

export function TruthRecoveryStrip({ recovering, unknownFresh }: Props) {
  if (!recovering) {
    return null;
  }
  const n = typeof unknownFresh === "number" && unknownFresh > 0 ? unknownFresh : null;
  return (
    <div
      data-testid="truth-recovery-strip"
      role="status"
      className="flex items-center gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-sm text-amber-600 dark:text-amber-400"
    >
      <XCircle className="h-4 w-4 shrink-0" aria-hidden="true" />
      <span>
        This workspace is recovering from a fault — session states are
        syncing{n !== null ? ` (${n} remaining)` : ""}. Busy badges may be
        stale until the sync completes.
      </span>
    </div>
  );
}
