// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, type RenderResult } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { vi } from "vitest";
import { BoardPage } from "./BoardPage";
import type { BoardProject, BoardTask } from "../api/board";
import { ApiClientError } from "../api/client";
import type { ApiError } from "../api/types";

// ─── Shared board page test harness ──────────────────────────────────────────

export const mockListProjects = vi.fn();
export const mockListProjectTasks = vi.fn();
export const mockListProjectEpics = vi.fn();
export const mockTaskEvents = vi.fn();
export const mockMoveStage = vi.fn();
export const mockCreateProject = vi.fn();
export const mockCreateEpic = vi.fn();
export const mockGetEpic = vi.fn();
export const mockCreateTask = vi.fn();
export const mockUpdateTask = vi.fn();
export const mockDeleteTask = vi.fn();
export const mockAddDependency = vi.fn();
export const mockRemoveDependency = vi.fn();
export const mockStartTask = vi.fn();
export const mockPauseTask = vi.fn();
export const mockResumeTask = vi.fn();
export const mockRearmTask = vi.fn();
export const mockActivateEpic = vi.fn();
export const mockPauseEpic = vi.fn();
export const mockArchiveEpic = vi.fn();
export const mockUnarchiveEpic = vi.fn();
export const mockDeleteEpic = vi.fn();
export const mockArchiveProject = vi.fn();
export const mockUnarchiveProject = vi.fn();
export const mockWorkspacesList = vi.fn();
// Board config ON the board (owner ruling 2026-10-28): the defaults
// dialog + per-project Configure panels run inside BoardPage.
export const mockGetUserBoardConfig = vi.fn();
export const mockSetUserBoardConfig = vi.fn();
export const mockGetProjectBoardConfig = vi.fn();
export const mockSetProjectBoardConfig = vi.fn();
export const mockUpdateProject = vi.fn();
export const mockAdoptProject = vi.fn();

vi.mock("../api/board", () => ({
  boardApi: {
    listProjects: () => mockListProjects(),
    listProjectTasks: (id: string, stage?: string) => mockListProjectTasks(id, stage),
    listProjectEpics: (id: string) => mockListProjectEpics(id),
    taskEvents: (id: string, limit?: number) => mockTaskEvents(id, limit),
    moveStage: (id: string, to: string, ev?: string) => mockMoveStage(id, to, ev),
    startTask: (id: string) => mockStartTask(id),
    pauseTask: (id: string) => mockPauseTask(id),
    resumeTask: (id: string) => mockResumeTask(id),
    rearmTask: (id: string) => mockRearmTask(id),
    createProject: (input: unknown) => mockCreateProject(input),
    createEpic: (pid: string, input: unknown) => mockCreateEpic(pid, input),
    getEpic: (id: string) => mockGetEpic(id),
    createTask: (eid: string, input: unknown) => mockCreateTask(eid, input),
    updateTask: (id: string, input: unknown) => mockUpdateTask(id, input),
    deleteTask: (id: string, reconnect?: boolean) => mockDeleteTask(id, reconnect),
    addDependency: (id: string, dep: string) => mockAddDependency(id, dep),
    removeDependency: (id: string, dep: string) => mockRemoveDependency(id, dep),
    activateEpic: (id: string) => mockActivateEpic(id),
    pauseEpic: (id: string) => mockPauseEpic(id),
    archiveEpic: (id: string) => mockArchiveEpic(id),
    unarchiveEpic: (id: string) => mockUnarchiveEpic(id),
    deleteEpic: (id: string, force?: boolean) => mockDeleteEpic(id, force),
    archiveProject: (id: string) => mockArchiveProject(id),
    unarchiveProject: (id: string) => mockUnarchiveProject(id),
    getUserBoardConfig: () => mockGetUserBoardConfig(),
    setUserBoardConfig: (input: unknown) => mockSetUserBoardConfig(input),
    getProjectBoardConfig: (id: string) => mockGetProjectBoardConfig(id),
    setProjectBoardConfig: (id: string, input: unknown) => mockSetProjectBoardConfig(id, input),
    updateProject: (id: string, input: unknown) => mockUpdateProject(id, input),
    adoptProject: (id: string, targetWorkspaceId: string) => mockAdoptProject(id, targetWorkspaceId),
  },
  BOARD_REVIEW_COLUMNS: ["off", "manual", "auto"],
  newBoardRequestId: () => "req-test",
}));

vi.mock("../api/workspaces", () => ({
  workspacesApi: { list: () => mockWorkspacesList() },
}));

export const PROJECT_A: BoardProject = {
  id: "proj-uuid-a",
  short_id: "prj-aaaa1111",
  user_id: "u1",
  name: "Apollo",
  target_workspace_id: "ws-1",
  worker_slots: 2,
  tags: [],
  status: "active",
  created_at: "2026-10-01T00:00:00Z",
  updated_at: "2026-10-01T00:00:00Z",
};

export const PROJECT_B: BoardProject = {
  id: "proj-uuid-b",
  short_id: "prj-bbbb2222",
  user_id: "u1",
  name: "Borealis",
  target_workspace_id: "ws-1",
  worker_slots: 1,
  tags: [],
  status: "active",
  created_at: "2026-10-02T00:00:00Z",
  updated_at: "2026-10-02T00:00:00Z",
};

/** #1832 item 3: the archived-project state (kebab shows Unarchive). */
export const PROJECT_ARCHIVED: BoardProject = {
  ...PROJECT_B,
  id: "proj-uuid-arc",
  short_id: "prj-arch3333",
  name: "Archived Lane",
  status: "archived",
};

const base = {
  description: "",
  paused: false,
  pending_input: false,
  project_name: "Apollo",
  epic_name: "E1",
  tags: [] as string[],
  acceptance_criteria: [] as Array<{ text: string; met: boolean }>,
  is_blocked: false,
  claim_incremented_attempts: false,
  stage_entered_at: "2026-10-10T00:00:00Z",
  created_at: "2026-10-10T00:00:00Z",
  updated_at: "2026-10-10T00:00:00Z",
  attempts: 0,
  last_attempt_failed: false,
  failure_count: 0,
};

export const TASK_FAILED: BoardTask = {
  ...base,
  id: "task-uuid-f",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-ffff0009",
  title: "Crash looping",
  stage: "backlog",
  attempts: 2,
  last_attempt_failed: true,
  failure_count: 2,
};

export const TASK_BACKLOG: BoardTask = {
  ...base,
  id: "task-uuid-1",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-aaaa0001",
  title: "Write charter",
  stage: "backlog",
};

export const TASK_IN_PROGRESS: BoardTask = {
  ...base,
  id: "task-uuid-2",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-bbbb0002",
  title: "Implement engine",
  stage: "in_progress",
  // The #1922 warm wire shape: the read edge serves the session PHRASE
  // (the 2026-10-29 ruling's link target + display text).
  assignee_session: "amber-falcon-glides",
  attempts: 1,
  // The kebab's per-criterion toggles (owner ask 2026-11-14) pin on
  // this row: one met, one unmet, both directions exercised.
  acceptance_criteria: [
    { text: "Engine compiles the charter", met: true },
    { text: "Engine rejects a seedless node", met: false },
  ],
};

/** A paused in_progress row (the #1747 lever's visible state) — the
 * kebab's Resume item and the optimistic paused-badge flip pin here. */
export const TASK_PAUSED: BoardTask = {
  ...base,
  id: "task-uuid-9",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-99990009",
  title: "Held for later",
  stage: "in_progress",
  paused: true,
};

export const TASK_IN_REVIEW: BoardTask = {
  ...base,
  id: "task-uuid-3",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-cccc0003",
  title: "Review drag arm",
  stage: "in_review",
  // #1959 + the 2026-10-29 ruling: a review-lifecycle row carries the
  // IMPLEMENTER (the original worker; the assignee, when present, is
  // the reviewer) as a resolvable session ref.
  implementer_session: "brave-osprey-lands",
};

export const TASK_DONE: BoardTask = {
  ...base,
  id: "task-uuid-4",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-1",
  short_id: "tsk-dddd0004",
  title: "Ship design doc",
  stage: "done",
};

export const TASK_BLOCKED: BoardTask = {
  ...base,
  id: "task-uuid-5",
  project_id: "proj-uuid-a",
  epic_id: "epic-uuid-2",
  short_id: "tsk-eeee0005",
  title: "Blocked follow-up",
  stage: "backlog",
  epic_name: "E2",
  is_blocked: true,
  blocked_by: ["tsk-cccc0003"],
  tags: ["pr:1702"],
};

/** 000050: a worker-question park is a FLAGGED in_progress row (the
 * badge rides the real stage — never a costume column). */
export const TASK_PENDING: BoardTask = {
  ...base,
  id: "task-uuid-6",
  project_id: "proj-uuid-b",
  epic_id: "epic-uuid-1",
  short_id: "tsk-ffff0006",
  title: "Waiting on human",
  stage: "in_progress",
  pending_input: true,
  pending_origin: "worker",
  attempts: 3,
  project_name: "Borealis",
};

/** The failure terminus (attempts exhausted / wedge verdict): the side
 * column's resident, holding pending_origin='escalated' as the re-arm
 * marker. */
export const TASK_ESCALATED: BoardTask = {
  ...base,
  id: "task-uuid-8",
  project_id: "proj-uuid-b",
  epic_id: "epic-uuid-1",
  short_id: "tsk-ffff0008",
  title: "Exhausted retries",
  stage: "failed",
  pending_origin: "escalated",
  attempts: 3,
  last_attempt_failed: true,
  failure_count: 3,
  project_name: "Borealis",
};

export function defaultTasks(): BoardTask[] {
  return [TASK_BACKLOG, TASK_IN_PROGRESS, TASK_IN_REVIEW, TASK_DONE, TASK_BLOCKED, TASK_PENDING, TASK_ESCALATED, TASK_FAILED];
}

/** Seeds the standard two-project board. Returns the seeded task list
 * (callers derive updated states from it). */
export function seedBoard(tasks: BoardTask[] = defaultTasks(), projects: BoardProject[] = [PROJECT_A, PROJECT_B]): BoardTask[] {
  mockListProjects.mockResolvedValue(projects);
  mockListProjectTasks.mockImplementation(async (pid: string) => tasks.filter((t) => t.project_id === pid));
  // #1832 r2: the GET /me/projects/:id/epics read — empty by default so
  // the task-derived bands of the r1 rows keep exercising the fallback;
  // the r2 rows override this with server-truth fixtures.
  mockListProjectEpics.mockResolvedValue([]);
  mockWorkspacesList.mockResolvedValue({
    items: [{ id: "ws-1", name: "Main", userId: "u1", runtime: "python", storageSize: "1Gi", createdAt: "", updatedAt: "" }],
  });
  // Board config (the on-board panels): the flipped-default posture —
  // auto review + auto reviewer, no stored personas anywhere.
  mockGetUserBoardConfig.mockResolvedValue({ reviewColumn: "auto", autoAssignReviewer: true, defaultWorkerSlots: 2 });
  mockSetUserBoardConfig.mockImplementation(async (input: unknown) => input);
  mockGetProjectBoardConfig.mockResolvedValue({
    project_id: "p",
    overrides: {},
    effective: { reviewColumn: "auto", autoAssignReviewer: true, defaultWorkerSlots: 2 },
  });
  mockSetProjectBoardConfig.mockImplementation(async (_id: string, input: unknown) => input);
  mockUpdateProject.mockImplementation(async (_id: string, input: unknown) => input);
  return tasks;
}

export function renderBoard(initialEntry = "/board"): RenderResult & { queryClient: QueryClient } {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const utils = render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <BoardPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  // #1964 r1: the client rides along so tests can simulate the
  // board.event/window-focus refetch trigger (invalidateQueries
  // ["board"]) — the cross-context update path.
  return { ...utils, queryClient: qc };
}

/** Builds the board ApiClientError shape (404+suggestions / 409+code). */
export function boardError(status: number, body: ApiError): ApiClientError {
  return new ApiClientError(status, body);
}

// jsdom has no DataTransfer; drag arms construct one explicitly.
export function makeDataTransfer() {
  const store = new Map<string, string>();
  return {
    setData: (type: string, value: string) => store.set(type, value),
    getData: (type: string) => store.get(type) ?? "",
    effectAllowed: "move",
    dropEffect: "move",
    types: [...store.keys()],
  };
}
