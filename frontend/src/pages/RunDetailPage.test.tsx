// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// RunDetailPage had no tests (coverage audit S11 / gap 10). The load-failure
// states are the ones that matter most: before this, a failed run fetch
// left the page on a spinner forever, a failed node fetch read as
// "No node runs recorded.", and a refused cancel (409: the run went
// terminal first, audit L1) was silently dropped.

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { RunDetailPage } from "./RunDetailPage";
import { ApiClientError } from "../api/client";
import type { NodeRun, WorkflowRun } from "../api/workflows";

const runApiMock = vi.hoisted(() => ({
  get: vi.fn(),
  nodes: vi.fn(),
  cancel: vi.fn(),
}));

vi.mock("../api/workflows", () => ({ runApi: runApiMock }));

function baseRun(over: Partial<WorkflowRun> = {}): WorkflowRun {
  return {
    id: "run-12345678-abcd",
    workflowId: "wf-1",
    status: "succeeded",
    createdAt: "2026-12-28T10:00:00Z",
    updatedAt: "2026-12-28T10:00:05Z",
    startedAt: "2026-12-28T10:00:01Z",
    finishedAt: "2026-12-28T10:00:05Z",
    ...over,
  };
}

function node(over: Partial<NodeRun> = {}): NodeRun {
  return {
    id: "nr-1",
    nodeId: "start",
    nodeType: "script",
    status: "succeeded",
    attempt: 1,
    startedAt: "2026-12-28T10:00:01Z",
    finishedAt: "2026-12-28T10:00:03Z",
    ...over,
  };
}

function renderPage() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
  return { qc, ...render(
    <QueryClientProvider client={qc}>
      <MemoryRouter initialEntries={["/runs/run-12345678-abcd"]}>
        <Routes>
          <Route path="/runs/:runId" element={<RunDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  ) };
}

beforeEach(() => {
  runApiMock.get.mockReset();
  runApiMock.nodes.mockReset();
  runApiMock.cancel.mockReset();
});

describe("RunDetailPage", () => {
  it("renders a finished run with its nodes and final output", async () => {
    runApiMock.get.mockResolvedValue(baseRun({ output: { result: "done" } }));
    runApiMock.nodes.mockResolvedValue([node(), node({ id: "nr-2", nodeId: "end", errorCode: undefined })]);
    renderPage();

    expect(await screen.findByText("Run run-1234")).toBeInTheDocument();
    expect(screen.getByText("succeeded")).toBeInTheDocument();
    expect(await screen.findByText("start")).toBeInTheDocument();
    expect(screen.getByText("end")).toBeInTheDocument();
    expect(screen.getByText("Final Output")).toBeInTheDocument();
    expect(screen.queryByText("Cancel Run")).not.toBeInTheDocument();
    expect(runApiMock.get).toHaveBeenCalledWith("run-12345678-abcd");
  });

  it("shows an error with a retry when the run fails to load, instead of spinning", async () => {
    runApiMock.get.mockRejectedValueOnce(new ApiClientError(500, { error: "failed to get run" }));
    runApiMock.nodes.mockResolvedValue([]);
    renderPage();

    expect(await screen.findByText("Could not load this run.")).toBeInTheDocument();
    expect(screen.getByText("failed to get run")).toBeInTheDocument();

    runApiMock.get.mockResolvedValueOnce(baseRun());
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("Run run-1234")).toBeInTheDocument();
    expect(screen.queryByText("Could not load this run.")).not.toBeInTheDocument();
  });

  it("shows a 404 run as a load failure", async () => {
    runApiMock.get.mockRejectedValue(new ApiClientError(404, { error: "run not found" }));
    runApiMock.nodes.mockResolvedValue([]);
    renderPage();
    expect(await screen.findByText("Could not load this run.")).toBeInTheDocument();
    expect(screen.getByText("run not found")).toBeInTheDocument();
  });

  it("says the node runs failed to load rather than that there are none", async () => {
    runApiMock.get.mockResolvedValue(baseRun());
    runApiMock.nodes.mockRejectedValueOnce(new ApiClientError(500, { error: "failed to list nodes" }));
    renderPage();

    expect(await screen.findByText(/Could not load node runs: failed to list nodes/)).toBeInTheDocument();
    expect(screen.queryByText("No node runs recorded.")).not.toBeInTheDocument();

    runApiMock.nodes.mockResolvedValueOnce([node()]);
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("start")).toBeInTheDocument();
  });

  it("surfaces a refused cancel and refreshes the run's status", async () => {
    runApiMock.get
      .mockResolvedValueOnce(baseRun({ status: "running", finishedAt: undefined }))
      .mockResolvedValue(baseRun({ status: "succeeded" }));
    runApiMock.nodes.mockResolvedValue([node({ status: "running", finishedAt: undefined })]);
    runApiMock.cancel.mockRejectedValue(
      new ApiClientError(409, { error: "run is already in terminal state: succeeded" }),
    );
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: /Cancel Run/ }));
    expect(
      await screen.findByText("Cancel failed: run is already in terminal state: succeeded"),
    ).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText("succeeded")).toBeInTheDocument());
    expect(screen.queryByRole("button", { name: /Cancel Run/ })).not.toBeInTheDocument();
  });

  it("shows the run's error envelope and error code for a failed run", async () => {
    runApiMock.get.mockResolvedValue(
      baseRun({ status: "failed", errorCode: "node_failed", error: { error: "node end failed: boom" } }),
    );
    runApiMock.nodes.mockResolvedValue([]);
    renderPage();
    expect(await screen.findByText("node_failed")).toBeInTheDocument();
    expect(screen.getByText(/node end failed: boom/)).toBeInTheDocument();
    expect(await screen.findByText("No node runs recorded.")).toBeInTheDocument();
  });

  // A running run polls every 3s, so a failed background refetch is routine.
  // The error screens replace the page only when there is no data at all.
  it("keeps showing a loaded run when a background refetch fails", async () => {
    runApiMock.get.mockResolvedValueOnce(baseRun({ status: "running", finishedAt: undefined }));
    runApiMock.nodes.mockResolvedValue([node()]);
    const { qc } = renderPage();
    expect(await screen.findByText("Run run-1234")).toBeInTheDocument();

    runApiMock.get.mockRejectedValueOnce(new ApiClientError(503, { error: "upstream unavailable" }));
    await qc.refetchQueries({ queryKey: ["run", "run-12345678-abcd"] });
    await waitFor(() =>
      expect(qc.getQueryState(["run", "run-12345678-abcd"])?.status).toBe("error"),
    );

    expect(screen.getByText("Run run-1234")).toBeInTheDocument();
    expect(screen.getByText("running")).toBeInTheDocument();
    expect(screen.queryByText("Could not load this run.")).not.toBeInTheDocument();
  });

  it("keeps showing loaded node runs when a background refetch fails", async () => {
    runApiMock.get.mockResolvedValue(baseRun());
    runApiMock.nodes.mockResolvedValueOnce([node()]);
    const { qc } = renderPage();
    expect(await screen.findByText("start")).toBeInTheDocument();

    runApiMock.nodes.mockRejectedValueOnce(new ApiClientError(503, { error: "upstream unavailable" }));
    await qc.refetchQueries({ queryKey: ["run-nodes", "run-12345678-abcd"] });
    await waitFor(() =>
      expect(qc.getQueryState(["run-nodes", "run-12345678-abcd"])?.status).toBe("error"),
    );

    expect(screen.getByText("start")).toBeInTheDocument();
    expect(screen.queryByText(/Could not load node runs/)).not.toBeInTheDocument();
  });
});
