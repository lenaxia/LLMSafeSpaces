// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Backpressure.test.tsx — the 2026-12-27 backpressure surfaces: the
// StoryCard badge for memory_guard/backpressure (beside the existing
// concurrency badge, carrying the board's guard copy + the guard's own
// numbers), the project banner (only while the DEBOUNCED state is
// active: what is gated, since when, the numbers, the reasons), and the
// workspace-level indicator (folded per target workspace).

import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { describe, it, expect } from "vitest";
import { StoryCard } from "./StoryCard";
import {
  BackpressureBanner,
  BackpressureIndicator,
  backpressureByWorkspace,
  formatPressureBytes,
  pressureNumbers,
} from "./Backpressure";
import type { BoardPressure, BoardProject, BoardTask } from "../../api/board";
import { BOARD_GUARD_MESSAGES } from "../../lib/boardRules";

const GiB = 1 << 30;
const NOW = Date.parse("2026-12-27T08:00:00Z");

// The 2026-12-27 incident's numbers (the task read's own note).
const ACTIVE: BoardPressure = {
  workspace_id: "ws-1",
  active: true,
  since: "2026-12-27T07:18:00Z",
  deferring: true,
  cpu: 1,
  memory: 0.99,
  available: Math.round(187.8 * (1 << 20)),
  floor: Math.round(2.4 * GiB),
  reopen_above: Math.round(6.4 * GiB),
  limit: 16 * GiB,
  reasons: [
    "backpressure: cpu 100%, memory 99%",
    "memory guard: available 187.8 MiB below the spawn-admission floor 2.4 GiB (limit 16.0 GiB)",
  ],
  gated: "new claim mints into this workspace (story claims, re-claims, reviewer spawns) are deferred",
};

const TASK: BoardTask = {
  id: "task-uuid-9",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-cccc0009",
  title: "Ready but held",
  description: "",
  stage: "backlog",
  pending_input: false,
  paused: false,
  project_name: "Apollo",
  epic_name: "E1",
  tags: [],
  acceptance_criteria: [],
  is_blocked: false,
  claim_incremented_attempts: false,
  last_attempt_failed: false,
  failure_count: 0,
  attempts: 0,
  stage_entered_at: "2026-12-27T07:00:00Z",
  created_at: "2026-12-27T07:00:00Z",
  updated_at: "2026-12-27T07:00:00Z",
};

function renderCard(task: BoardTask) {
  return render(
    <MemoryRouter>
      <StoryCard task={task} projectTasks={[]} onOpen={() => {}} onDetails={() => {}} kebabItems={[]} />
    </MemoryRouter>,
  );
}

describe("StoryCard backpressure badge", () => {
  it("renders for waiting_on=memory_guard with the guard copy and the numbers", () => {
    const note = "backpressure: cpu 100%, memory 99%; memory guard: available 187.8 MiB below the spawn-admission floor 2.4 GiB (limit 16.0 GiB)";
    renderCard({ ...TASK, waiting_on: "memory_guard", backpressure: note });
    const badge = screen.getByTestId("backpressure-badge-tsk-cccc0009");
    expect(badge).toHaveTextContent("waiting: backpressure");
    expect(badge.getAttribute("title")).toContain(BOARD_GUARD_MESSAGES.backpressure);
    expect(badge.getAttribute("title")).toContain("available 187.8 MiB below the spawn-admission floor");
  });

  it("renders for waiting_on=backpressure (the pressure latch / clear dwell)", () => {
    renderCard({ ...TASK, waiting_on: "backpressure" });
    const badge = screen.getByTestId("backpressure-badge-tsk-cccc0009");
    expect(badge.getAttribute("title")).toBe(BOARD_GUARD_MESSAGES.backpressure);
  });

  it("sits alongside the concurrency badge, never in place of it", () => {
    renderCard({ ...TASK, waiting_on: "concurrency_limit" });
    expect(screen.getByText("waiting: concurrency")).toBeInTheDocument();
    expect(screen.queryByTestId("backpressure-badge-tsk-cccc0009")).toBeNull();
  });

  it("names a structural gate (draft epic) instead of the concurrency cap (2026-12-28)", () => {
    renderCard({ ...TASK, waiting_on: "epic_draft", waiting_detail: "the epic is a draft" });
    const badge = screen.getByTestId("waiting-gate-badge-tsk-cccc0009");
    expect(badge.textContent).toBe("waiting: epic draft");
    expect(badge.getAttribute("title")).toBe("the epic is a draft");
    expect(screen.queryByText("waiting: concurrency")).toBeNull();
  });

  it("carries the cap's live-claim numbers on the concurrency badge", () => {
    renderCard({ ...TASK, waiting_on: "concurrency_limit", waiting_detail: "per-user claim cap: 8 live claims of cap 8" });
    expect(screen.getByText("waiting: concurrency").getAttribute("title")).toBe("per-user claim cap: 8 live claims of cap 8");
  });

  it("is absent on an unpressured row", () => {
    renderCard(TASK);
    expect(screen.queryByTestId("backpressure-badge-tsk-cccc0009")).toBeNull();
  });
});

describe("BackpressureBanner", () => {
  it("renders while active: what is gated, since when, the numbers, the reasons", () => {
    render(<BackpressureBanner project={{ short_id: "prj-apollo", pressure: ACTIVE }} gatedReady={12} now={NOW} />);
    const banner = screen.getByTestId("backpressure-banner-prj-apollo");
    expect(banner).toHaveAttribute("role", "status");
    expect(banner).toHaveTextContent("Backpressure — new claims are gated");
    expect(screen.getByTestId("backpressure-since-prj-apollo")).toHaveTextContent("since 42m ago");
    expect(screen.getByTestId("backpressure-gated-prj-apollo")).toHaveTextContent("12 ready stories held");
    expect(screen.getByTestId("backpressure-numbers-prj-apollo")).toHaveTextContent(
      "cpu 100% · memory 99% · available 187.8 MiB (floor 2.4 GiB, reopens above 6.4 GiB, limit 16.0 GiB)",
    );
    const reasons = screen.getByTestId("backpressure-reasons-prj-apollo");
    expect(reasons).toHaveTextContent("backpressure: cpu 100%, memory 99%");
    expect(reasons).toHaveTextContent("below the spawn-admission floor 2.4 GiB");
    expect(banner).toHaveTextContent("are deferred");
    expect(banner).not.toHaveTextContent("clearing");
  });

  it("marks the clear dwell (active, the guard already reads open)", () => {
    render(
      <BackpressureBanner project={{ short_id: "prj-apollo", pressure: { ...ACTIVE, deferring: false, reasons: [] } }} now={NOW} />,
    );
    expect(screen.getByTestId("backpressure-banner-prj-apollo")).toHaveTextContent("clearing");
    expect(screen.queryByTestId("backpressure-reasons-prj-apollo")).toBeNull();
  });

  it("renders nothing when inactive or absent (the start dwell is not announced)", () => {
    const { container, rerender } = render(
      <BackpressureBanner project={{ short_id: "prj-apollo", pressure: { ...ACTIVE, active: false, since: undefined } }} now={NOW} />,
    );
    expect(container).toBeEmptyDOMElement();
    rerender(<BackpressureBanner project={{ short_id: "prj-apollo", pressure: null }} now={NOW} />);
    expect(container).toBeEmptyDOMElement();
  });
});

describe("workspace-level indicator", () => {
  it("renders the marker with the numbers for an active workspace", () => {
    render(<BackpressureIndicator pressure={ACTIVE} />);
    const ind = screen.getByTestId("backpressure-indicator-ws-1");
    expect(ind.getAttribute("aria-label")).toContain("Backpressure: new board claims gated");
    expect(ind.getAttribute("aria-label")).toContain("cpu 100%");
    expect(ind.getAttribute("title")).toContain(BOARD_GUARD_MESSAGES.backpressure);
  });

  it("renders nothing for an inactive or unknown workspace", () => {
    const { container } = render(<BackpressureIndicator pressure={{ ...ACTIVE, active: false }} />);
    expect(container).toBeEmptyDOMElement();
    const { container: c2 } = render(<BackpressureIndicator pressure={undefined} />);
    expect(c2).toBeEmptyDOMElement();
  });

  it("folds projects per target workspace, active states only", () => {
    const base = { user_id: "u", worker_slots: 2, tags: [], status: "active", created_at: "", updated_at: "" };
    const projects: BoardProject[] = [
      { ...base, id: "p1", short_id: "prj-a", name: "A", target_workspace_id: "ws-1", pressure: ACTIVE },
      { ...base, id: "p2", short_id: "prj-b", name: "B", target_workspace_id: "ws-2", pressure: { ...ACTIVE, workspace_id: "ws-2", active: false } },
      { ...base, id: "p3", short_id: "prj-c", name: "C", target_workspace_id: "ws-3" },
    ];
    const m = backpressureByWorkspace(projects);
    expect([...m.keys()]).toEqual(["ws-1"]);
    expect(backpressureByWorkspace(undefined).size).toBe(0);
  });
});

describe("number renders", () => {
  it("formats bytes at the guard's scale", () => {
    expect(formatPressureBytes(16 * GiB)).toBe("16.0 GiB");
    expect(formatPressureBytes(187.8 * (1 << 20))).toBe("187.8 MiB");
    expect(pressureNumbers({ workspace_id: "w", active: true, deferring: true, reasons: [] })).toBe("");
  });
});
