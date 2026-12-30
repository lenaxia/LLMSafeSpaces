import { useEffect, useRef } from "react";
import { useQuery } from "@tanstack/react-query";
import { workspacesApi } from "../../api/workspaces";
import { cn } from "../../lib/utils";

// SessionQuotaStrip renders the workspace's session caps in the session
// list (S8, settings audit F22 / 03 §2: the owner's 2026-12-21 ruling —
// the limits are CLEARLY DISPLAYED in mcp/api/sdk/ux; before this the
// GET /session-quota surface had no UI consumer).
//
// Its cache key is deliberately NOT under ["sessions", wsId]: several
// consumers iterate every ["sessions", <wsId>] entry and read it as the
// session-list shape (SessionActivityProvider's seedBusy), so a quota
// object there would be misread. Freshness instead rides the session
// count the list already holds: a create/delete moves it and refetches.
export function SessionQuotaStrip({ workspaceId, sessionCount }: { workspaceId: string; sessionCount: number }) {
  const { data, isError, refetch } = useQuery({
    queryKey: ["session-quota", workspaceId],
    queryFn: () => workspacesApi.getSessionQuota(workspaceId),
    enabled: !!workspaceId,
    staleTime: 30_000,
    refetchInterval: 60_000,
    refetchOnWindowFocus: true,
  });

  const lastCount = useRef(sessionCount);
  useEffect(() => {
    if (lastCount.current !== sessionCount) {
      lastCount.current = sessionCount;
      void refetch();
    }
  }, [sessionCount, refetch]);

  if (isError || !data) return null;

  const state = data.degraded ? "degraded" : data.creationDisabled ? "full" : "ok";
  // One entry per cap (S8 criterion 3). The top-level cap counts only the
  // user's own sessions; board workers and preserved routine sessions ride
  // their own retention caps, shown beside it. A class the server does not
  // report is left out; an unreadable count shows the cap alone.
  const caps: { key: string; label: string; count?: number; max: number; hint: string }[] = [
    {
      key: "sessions",
      label: "Sessions",
      count: data.topLevelSessions,
      max: data.maxTopLevelSessions,
      hint: "Your own top-level sessions (archived included). Creation stops at the cap.",
    },
    {
      key: "workers",
      label: "Workers",
      count: data.workerSessions,
      max: data.maxWorkerSessions,
      hint: "Board workers running now. The oldest is evicted past the cap.",
    },
  ];
  if (data.maxRetainedWorkerSessions !== undefined) {
    caps.push({
      key: "kept-workers",
      label: "Kept workers",
      count: data.retainedWorkerSessions,
      max: data.maxRetainedWorkerSessions,
      hint: "Worker sessions kept for review. The oldest are deleted past the cap; they never count against Sessions.",
    });
  }
  if (data.maxRoutineSessions !== undefined) {
    caps.push({
      key: "routines",
      label: "Routine sessions",
      count: data.routineSessions,
      max: data.maxRoutineSessions,
      hint: "Sessions kept by routines. The oldest are deleted past the cap; they never count against Sessions.",
    });
  }
  return (
    <div
      className={cn(
        "px-2 py-0.5 text-[11px] leading-tight text-muted-foreground/80",
        state === "full" && "text-amber-600 dark:text-amber-400",
      )}
      data-testid="session-quota"
      data-state={state}
      title="Session limits for this workspace (set by the administrator)"
    >
      {data.degraded ? (
        <span>
          {caps
            .map((cap) =>
              cap.key === "sessions" || cap.key === "workers" || cap.count === undefined
                ? `${cap.label} max ${cap.max}`
                : `${cap.label} ${cap.count}/${cap.max}`,
            )
            .join(" · ")}{" "}
          (counts unavailable)
        </span>
      ) : (
        <span>
          {caps.map((cap, i) => (
            <span key={cap.key} data-testid={`session-quota-${cap.key}`} title={cap.hint}>
              {i > 0 && " · "}
              {cap.label} {cap.count ?? "?"}/{cap.max}
            </span>
          ))}
        </span>
      )}
      {data.creationDisabled && data.reason && (
        <div data-testid="session-quota-reason">{data.reason}</div>
      )}
    </div>
  );
}
