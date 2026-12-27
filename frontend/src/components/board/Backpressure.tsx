// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

/**
 * Backpressure.tsx — the board backpressure surfaces (2026-12-27, owner
 * ask "we need a way to indicate back pressure"). ONE source: the
 * project row's `pressure` field (pkg/board/pressure_state.go — the
 * DEBOUNCED state over the spawn-admission guard). Three renders:
 *
 *  - BackpressureBanner: the project swimlane's header banner while the
 *    state is active — what is gated, since when, and the numbers.
 *  - BackpressureIndicator: the small workspace-level marker (the
 *    sidebar's workspace row), visible outside the board.
 *  - useWorkspaceBackpressure: the indicator's data hook — the board's
 *    own projects query (same key), folded per target workspace.
 *
 * The copy for "why" is the board's guard vocabulary
 * (BOARD_GUARD_MESSAGES.backpressure) — the same line a refused manual
 * start shows.
 */

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { AlertTriangle } from "lucide-react";
import { boardApi } from "../../api/board";
import type { BoardPressure, BoardProject } from "../../api/board";
import { BOARD_GUARD_MESSAGES } from "../../lib/boardRules";
import { formatRelativeTime } from "../../lib/time";
import { useNow } from "../../hooks/useNow";
import { cn } from "../../lib/utils";

/** Human byte render (GiB/MiB — the guard's own scale). */
export function formatPressureBytes(b: number): string {
  if (b >= 1 << 30) return `${(b / (1 << 30)).toFixed(1)} GiB`;
  if (b >= 1 << 20) return `${(b / (1 << 20)).toFixed(1)} MiB`;
  return `${Math.round(b / 1024)} KiB`;
}

function pct(v: number | undefined): string | null {
  return typeof v === "number" ? `${Math.round(v * 100)}%` : null;
}

/** The numbers line: "cpu 100% · memory 99% · available 187.8 MiB (floor 2.4 GiB, reopens above 6.4 GiB, limit 16.0 GiB)". */
export function pressureNumbers(p: BoardPressure): string {
  const parts: string[] = [];
  const cpu = pct(p.cpu);
  const mem = pct(p.memory);
  if (cpu) parts.push(`cpu ${cpu}`);
  if (mem) parts.push(`memory ${mem}`);
  if (typeof p.available === "number") {
    const extra: string[] = [];
    if (typeof p.floor === "number") extra.push(`floor ${formatPressureBytes(p.floor)}`);
    if (typeof p.reopen_above === "number") extra.push(`reopens above ${formatPressureBytes(p.reopen_above)}`);
    if (typeof p.limit === "number") extra.push(`limit ${formatPressureBytes(p.limit)}`);
    parts.push(`available ${formatPressureBytes(p.available)}${extra.length ? ` (${extra.join(", ")})` : ""}`);
  }
  return parts.join(" · ");
}

interface BannerProps {
  project: Pick<BoardProject, "short_id" | "pressure">;
  /** Ready stories the guard is holding (waiting_on=memory_guard). */
  gatedReady?: number;
  /** Clock injection for tests (ms epoch). */
  now?: number;
}

/** The project header banner: renders ONLY while the debounced state is active. */
export function BackpressureBanner({ project, gatedReady, now }: BannerProps) {
  const ticking = useNow();
  const p = project.pressure;
  if (!p || !p.active) return null;
  const clock = now ?? ticking;
  const since = p.since ? formatRelativeTime(p.since, clock) : null;
  const numbers = pressureNumbers(p);
  return (
    <div
      role="status"
      aria-live="polite"
      data-testid={`backpressure-banner-${project.short_id}`}
      className="flex flex-col gap-0.5 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-[11px] text-amber-800 dark:text-amber-300"
      title={BOARD_GUARD_MESSAGES.backpressure}
    >
      <div className="flex flex-wrap items-center gap-1.5 font-medium">
        <AlertTriangle className="h-3.5 w-3.5 flex-shrink-0" aria-hidden />
        <span>Backpressure — new claims are gated</span>
        {since && (
          <span className="font-normal" data-testid={`backpressure-since-${project.short_id}`} title={p.since}>
            since {since === "now" ? "just now" : `${since} ago`}
          </span>
        )}
        {typeof gatedReady === "number" && gatedReady > 0 && (
          <span className="font-normal" data-testid={`backpressure-gated-${project.short_id}`}>
            · {gatedReady} ready {gatedReady === 1 ? "story" : "stories"} held
          </span>
        )}
        {!p.deferring && <span className="font-normal opacity-80">· clearing</span>}
      </div>
      {numbers && (
        <div className="font-mono text-[10px]" data-testid={`backpressure-numbers-${project.short_id}`}>
          {numbers}
        </div>
      )}
      {p.reasons.length > 0 && (
        <ul className="list-none text-[10px]" data-testid={`backpressure-reasons-${project.short_id}`}>
          {p.reasons.map((r) => (
            <li key={r}>{r}</li>
          ))}
        </ul>
      )}
      <div className="text-[10px] opacity-80">{p.gated ?? BOARD_GUARD_MESSAGES.backpressure}</div>
    </div>
  );
}

/** Fold the projects list into the active pressure state per target workspace. */
export function backpressureByWorkspace(projects: BoardProject[] | undefined): Map<string, BoardPressure> {
  const out = new Map<string, BoardPressure>();
  for (const pr of projects ?? []) {
    const p = pr.pressure;
    if (!p || !p.active) continue;
    out.set(p.workspace_id || pr.target_workspace_id || "", p);
  }
  return out;
}

/** The workspace-level data hook: the board's projects query (same
 * key as the board page — one cache), refreshed on a slow cadence so
 * the indicator is live outside the board too. Errors render nothing. */
export function useWorkspaceBackpressure(): Map<string, BoardPressure> {
  const q = useQuery({
    queryKey: ["board", "projects"],
    queryFn: () => boardApi.listProjects(),
    refetchInterval: 60_000,
    staleTime: 30_000,
    retry: false,
  });
  const byWorkspace = useMemo(() => backpressureByWorkspace(q.data), [q.data]);
  return byWorkspace;
}

interface IndicatorProps {
  pressure: BoardPressure | undefined;
  className?: string;
}

/** The small workspace-level marker (sidebar row / status area). */
export function BackpressureIndicator({ pressure, className }: IndicatorProps) {
  if (!pressure || !pressure.active) return null;
  const numbers = pressureNumbers(pressure);
  const label = `Backpressure: new board claims gated${numbers ? ` (${numbers})` : ""}`;
  return (
    <span
      data-testid={`backpressure-indicator-${pressure.workspace_id}`}
      role="img"
      aria-label={label}
      title={`${BOARD_GUARD_MESSAGES.backpressure}${numbers ? `\n${numbers}` : ""}${pressure.reasons.length ? `\n${pressure.reasons.join("\n")}` : ""}`}
      className={cn("inline-flex flex-shrink-0 items-center text-amber-600 dark:text-amber-400", className)}
    >
      <AlertTriangle className="h-3 w-3" aria-hidden />
    </span>
  );
}
