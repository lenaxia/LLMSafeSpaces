import { useState } from "react";
import { useParams, useNavigate } from "react-router-dom";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { runApi } from "../api/workflows";
import { Badge, type BadgeVariant } from "../components/ui/Badge";
import { Spinner } from "../components/ui/Spinner";
import {
  CheckCircle2, XCircle, Clock, Loader2, SkipForward,
  Ban, AlertTriangle, ChevronDown, ChevronRight,
} from "lucide-react";

const STATUS_ICONS: Record<string, typeof CheckCircle2> = {
  succeeded: CheckCircle2,
  failed: XCircle,
  running: Loader2,
  pending: Clock,
  skipped: SkipForward,
  canceled: Ban,
  queued: Clock,
  timed_out: AlertTriangle,
};

const STATUS_COLORS: Record<string, string> = {
  succeeded: "text-green-500",
  failed: "text-red-500",
  running: "text-blue-500",
  pending: "text-muted-foreground",
  skipped: "text-muted-foreground",
  canceled: "text-orange-500",
  queued: "text-muted-foreground",
  timed_out: "text-yellow-500",
};

export function RunDetailPage() {
  const { runId } = useParams();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [expandedNodes, setExpandedNodes] = useState<Set<string>>(new Set());

  const {
    data: run,
    isLoading: runLoading,
    isError: runIsError,
    error: runError,
    refetch: refetchRun,
  } = useQuery({
    queryKey: ["run", runId],
    queryFn: () => runApi.get(runId!),
    refetchInterval: (q) => {
      const status = q.state.data?.status;
      return status === "running" || status === "queued" ? 3000 : false;
    },
  });

  const {
    data: nodes,
    isLoading: nodesLoading,
    isError: nodesIsError,
    error: nodesError,
    refetch: refetchNodes,
  } = useQuery({
    queryKey: ["run-nodes", runId],
    queryFn: () => runApi.nodes(runId!),
    refetchInterval: (q) => {
      const anyRunning = q.state.data?.some((n) => n.status === "running" || n.status === "pending");
      return anyRunning ? 3000 : false;
    },
  });

  const cancelMutation = useMutation({
    mutationFn: () => runApi.cancel(runId!),
    // Settled, not success: a 409 (the run went terminal first) must also
    // refresh the status shown.
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["run", runId] }),
  });

  // A failed load must not spin forever: with no data and an error, say
  // what failed and offer a retry (coverage audit S11). A failed
  // background refetch of an already-loaded run keeps showing it.
  if (!run && runIsError) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 p-4 text-center" role="alert">
        <XCircle className="h-6 w-6 text-destructive" />
        <p className="text-sm font-medium">Could not load this run.</p>
        <p className="text-xs text-muted-foreground">{errorMessage(runError)}</p>
        <div className="flex gap-2">
          <button
            onClick={() => navigate(-1)}
            className="rounded border border-border px-3 py-1 text-xs hover:bg-accent"
          >
            ← Back
          </button>
          <button
            onClick={() => void refetchRun()}
            className="rounded border border-border px-3 py-1 text-xs hover:bg-accent"
          >
            Retry
          </button>
        </div>
      </div>
    );
  }

  if (runLoading || !run) {
    return (
      <div className="flex h-full items-center justify-center"><Spinner /></div>
    );
  }

  const isRunning = run.status === "running" || run.status === "queued";

  const toggleNode = (id: string) => {
    setExpandedNodes((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  return (
    <div className="flex h-full flex-col overflow-hidden">
      <div className="border-b border-border px-4 py-3">
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-3">
            <button
              onClick={() => navigate(-1)}
              className="rounded border border-border px-2 py-1 text-xs hover:bg-accent"
            >
              ← Back
            </button>
            <h2 className="text-sm font-semibold">Run {run.id.slice(0, 8)}</h2>
            <StatusBadge status={run.status} />
            {run.errorCode && (
              <Badge variant="destructive" className="text-xs font-mono">{run.errorCode}</Badge>
            )}
          </div>
          {isRunning && (
            <button
              onClick={() => cancelMutation.mutate()}
              disabled={cancelMutation.isPending}
              className="flex items-center gap-1 rounded-md border border-destructive px-3 py-1 text-sm text-destructive hover:bg-destructive/10"
            >
              <Ban className="h-3.5 w-3.5" /> Cancel Run
            </button>
          )}
        </div>

        {cancelMutation.isError && (
          <p className="mt-2 text-xs text-destructive" role="alert">
            Cancel failed: {errorMessage(cancelMutation.error)}
          </p>
        )}

        <div className="mt-2 flex gap-4 text-xs text-muted-foreground">
          {run.createdAt && run.startedAt && (
            <span className="text-yellow-500">
              Wake-up: {Math.round((new Date(run.startedAt).getTime() - new Date(run.createdAt).getTime()) / 1000)}s
            </span>
          )}
          {run.startedAt && (
            <span>Started: {new Date(run.startedAt).toLocaleString()}</span>
          )}
          {run.finishedAt && (
            <span>Finished: {new Date(run.finishedAt).toLocaleString()}</span>
          )}
          {run.startedAt && run.finishedAt && (
            <span>
              Duration: {Math.round((new Date(run.finishedAt).getTime() - new Date(run.startedAt).getTime()) / 1000)}s
            </span>
          )}
          {run.triggerId && (
            <span>Trigger: {run.triggerId.slice(0, 8)}</span>
          )}
        </div>

        {!!run.error && (
          <div className="mt-2 rounded-md border border-destructive/30 bg-destructive/10 p-2 text-xs text-destructive">
            <pre className="whitespace-pre-wrap font-mono">{JSON.stringify(run.error, null, 2)}</pre>
          </div>
        )}
      </div>

      <div className="flex-1 overflow-y-auto p-4">
        {nodesLoading ? (
          <Spinner />
        ) : nodesIsError && !nodes ? (
          <div className="py-8 text-center text-sm" role="alert">
            <p className="text-destructive">Could not load node runs: {errorMessage(nodesError)}</p>
            <button
              onClick={() => void refetchNodes()}
              className="mt-2 rounded border border-border px-3 py-1 text-xs hover:bg-accent"
            >
              Retry
            </button>
          </div>
        ) : !nodes || nodes.length === 0 ? (
          <div className="py-8 text-center text-sm text-muted-foreground">
            {isRunning ? "Waiting for node execution to start..." : "No node runs recorded."}
          </div>
        ) : (
          <div className="space-y-2">
            {(nodes ?? []).map((node) => {
              const Icon = STATUS_ICONS[node.status] || Clock;
              const color = STATUS_COLORS[node.status] || "text-muted-foreground";
              const isExpanded = expandedNodes.has(node.id);
              const duration = node.startedAt && node.finishedAt
                ? Math.round((new Date(node.finishedAt).getTime() - new Date(node.startedAt).getTime()) / 1000)
                : null;

              return (
                <div key={node.id} className="rounded-lg border border-border">
                  <button
                    onClick={() => toggleNode(node.id)}
                    className="flex w-full items-center gap-3 p-3 text-left hover:bg-accent/50"
                  >
                    {isExpanded ? (
                      <ChevronDown className="h-3.5 w-3.5 text-muted-foreground" />
                    ) : (
                      <ChevronRight className="h-3.5 w-3.5 text-muted-foreground" />
                    )}
                    <Icon className={`h-4 w-4 ${color} ${node.status === "running" ? "animate-spin" : ""}`} />
                    <div className="flex-1">
                      <div className="flex items-center gap-2">
                        <span className="text-sm font-medium">{node.nodeId}</span>
                        <Badge variant="default" className="text-[10px] uppercase">{node.nodeType}</Badge>
                        {node.branch && (
                          <Badge variant="warning" className="text-[10px] font-mono">→ {node.branch}</Badge>
                        )}
                        {node.attempt > 1 && (
                          <span className="text-xs text-muted-foreground">attempt {node.attempt}</span>
                        )}
                      </div>
                      {node.errorCode && (
                        <span className="text-xs text-destructive font-mono">{node.errorCode}</span>
                      )}
                    </div>
                    {duration !== null && (
                      <span className="text-xs text-muted-foreground">{duration}s</span>
                    )}
                  </button>

                  {isExpanded && (
                    <div className="border-t border-border p-3 space-y-2">
                      {!!node.input && (
                        <DetailBlock label="Input" data={node.input} />
                      )}
                      {!!node.output && (
                        <DetailBlock label="Output" data={node.output} />
                      )}
                      {!!node.error && (
                        <DetailBlock label="Error" data={node.error} error />
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        )}

        {!!run.output && (
          <div className="mt-4 rounded-lg border border-green-500/30 bg-green-500/5 p-3">
            <h3 className="mb-2 text-xs font-semibold text-green-500">Final Output</h3>
            <pre className="overflow-x-auto whitespace-pre-wrap font-mono text-xs">
              {typeof run.output === "string" ? run.output : JSON.stringify(run.output, null, 2)}
            </pre>
          </div>
        )}
      </div>
    </div>
  );
}

function errorMessage(err: unknown): string {
  return err instanceof Error && err.message ? err.message : "Unknown error";
}

function StatusBadge({ status }: { status: string }) {
  const variant: BadgeVariant =
    status === "succeeded" ? "success" :
    status === "failed" || status === "timed_out" ? "destructive" :
    status === "canceled" ? "warning" :
    "default";
  return <Badge variant={variant} className="text-xs">{status}</Badge>;
}

function DetailBlock({ label, data, error }: { label: string; data: unknown; error?: boolean }) {
  return (
    <div>
      <div className={`mb-1 text-xs font-medium ${error ? "text-destructive" : "text-muted-foreground"}`}>{label}</div>
      <pre className={`overflow-x-auto rounded bg-muted p-2 text-xs font-mono ${error ? "text-destructive" : ""}`}>
        {typeof data === "string" ? data : JSON.stringify(data, null, 2)}
      </pre>
    </div>
  );
}
