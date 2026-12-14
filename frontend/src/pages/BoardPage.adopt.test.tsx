// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { screen, fireEvent, within, waitFor } from "@testing-library/react";
import { describe, it, expect, beforeEach, vi } from "vitest";
// boardTestUtils FIRST (its vi.mock registrations must evaluate before
// BoardPage resolves ../api/board).
import {
  renderBoard,
  seedBoard,
  defaultTasks,
  mockListProjects,
  mockWorkspacesList,
  mockAdoptProject,
  PROJECT_A,
  PROJECT_B,
} from "./boardTestUtils";
import type { BoardProject } from "../api/board";
import { ApiClientError } from "../api/client";

// #2309 adoption (design 0078 §5, issue #2309): orphan lanes (their
// source workspace is deleted) render the orphaned marker + the Adopt
// affordance; the picker lists the user's LIVE workspaces; the refusal
// renders loud and actionable. A live project renders no adopt
// affordance — adoption is orphan-only, the #1747 amendment.

/** An ORPHANED lane: the source workspace row is soft-deleted (the
 * read edge derives target_workspace_orphaned; design 0078 §2). */
const PROJECT_ORPHAN: BoardProject = {
  ...PROJECT_B,
  id: "proj-uuid-orphan",
  short_id: "prj-orphan9",
  name: "Orphaned Sprint",
  target_workspace_id: "ws-dead",
  target_workspace_name: "Retired Workspace",
  target_workspace_orphaned: true,
};

function seedAdoptableBoard() {
  seedBoard(defaultTasks(), [PROJECT_A, PROJECT_ORPHAN]);
  mockWorkspacesList.mockResolvedValue({
    items: [
      { id: "ws-live-1", name: "Primary" },
      { id: "ws-live-2", name: "Secondary" },
    ],
  });
}

describe("BoardPage #2309 — the adoption affordance", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    seedAdoptableBoard();
  });

  it("orphaned lanes render the orphaned marker + the Adopt affordance; live lanes render neither", async () => {
    renderBoard();
    await screen.findByTestId("swimlane-prj-aaaa1111");

    const orphanLane = screen.getByTestId("swimlane-prj-orphan9");
    expect(within(orphanLane).getByTestId("orphaned-prj-orphan9")).toBeTruthy();
    expect(within(orphanLane).getByTestId("adopt-prj-orphan9")).toBeTruthy();

    const liveLane = screen.getByTestId("swimlane-prj-aaaa1111");
    expect(within(liveLane).queryByTestId("adopt-prj-aaaa1111")).toBeNull();
    expect(within(liveLane).queryByTestId("orphaned-prj-aaaa1111")).toBeNull();
  });

  it("the Adopt dialog's picker lists only the user's live workspaces; confirming calls the adopt route", async () => {
    renderBoard();
    await screen.findByTestId("swimlane-prj-orphan9");

    fireEvent.click(screen.getByTestId("adopt-prj-orphan9"));
    const dialog = await screen.findByTestId("adopt-dialog");
    const picker = within(dialog).getByTestId("adopt-workspace") as HTMLSelectElement;
    await waitFor(() => expect(mockWorkspacesList).toHaveBeenCalled());

    await waitFor(() => expect(picker.options.length).toBe(3)); // placeholder + two live
    const optionTexts = Array.from(picker.options).map((o) => o.textContent);
    expect(optionTexts.join("|")).toContain("Primary");
    expect(optionTexts.join("|")).toContain("Secondary");
    // No deleted workspace ever renders (workspacesApi.list() carries
    // none — the design's read-edge discipline).

    // Confirm stays disabled until a destination is picked.
    const confirm = within(dialog).getByTestId("adopt-confirm") as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.change(picker, { target: { value: "ws-live-1" } });
    expect(confirm.disabled).toBe(false);

    mockAdoptProject.mockResolvedValueOnce({ ...PROJECT_ORPHAN, target_workspace_id: "ws-live-1", target_workspace_orphaned: false });
    fireEvent.click(confirm);
    await waitFor(() => expect(mockAdoptProject).toHaveBeenCalledWith("proj-uuid-orphan", "ws-live-1"));
  });

  it("the refusal renders loud and actionable inside the dialog (the amended ruling's message lands where the action was taken)", async () => {
    renderBoard();
    await screen.findByTestId("swimlane-prj-orphan9");

    fireEvent.click(screen.getByTestId("adopt-prj-orphan9"));
    const dialog = await screen.findByTestId("adopt-dialog");
    const picker = within(dialog).getByTestId("adopt-workspace") as HTMLSelectElement;
    await waitFor(() => expect(picker.options.length).toBe(3));
    fireEvent.change(picker, { target: { value: "ws-live-1" } });

    // The live-source refusal (design 0078 §3 case 1) — the loudest,
    // most actionable guard class.
    mockAdoptProject.mockRejectedValueOnce(
      new ApiClientError(403, {
        error: "board: guard workspace_binding: the source workspace still exists — live projects are not adoptable; adoption is for orphans whose source workspace is deleted (ruling #1747 amended 2026-12-13, issue #2309)",
        code: "workspace_binding",
      }),
    );
    fireEvent.click(within(dialog).getByTestId("adopt-confirm"));
    const error = await screen.findByTestId("adopt-error");
    expect(within(error).getByText(/the source workspace still exists/)).toBeTruthy();

    // The dialog stays open — the user can pick another destination and
    // retry; a second success clears the error.
    mockAdoptProject.mockResolvedValueOnce({ ...PROJECT_ORPHAN, target_workspace_id: "ws-live-2", target_workspace_orphaned: false });
    const picker2 = within(dialog).getByTestId("adopt-workspace") as HTMLSelectElement;
    fireEvent.change(picker2, { target: { value: "ws-live-2" } });
    fireEvent.click(within(dialog).getByTestId("adopt-confirm"));
    await waitFor(() => expect(screen.queryByTestId("adopt-error")).toBeNull());
  });

  it("the projects list drives the affordance (a listing without the orphan marker renders nothing)", async () => {
    // The marker is the gate: an orphan without the derived flag (a
    // pre-listflag response shape) renders no affordance rather than a
    // broken one.
    mockListProjects.mockImplementation(() =>
      Promise.resolve([PROJECT_A, { ...PROJECT_ORPHAN, target_workspace_orphaned: undefined }]),
    );
    renderBoard();
    await screen.findByTestId("swimlane-prj-aaaa1111");
    expect(screen.queryByTestId("adopt-prj-orphan9")).toBeNull();
  });
});
