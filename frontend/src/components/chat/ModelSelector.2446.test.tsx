import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { ModelSelector } from "./ModelSelector";

// Issue #2446 — pin: the MISSING-INDICATOR shape at the model selector.
//
// The model selector is a selection surface in the composer's options
// drawer (the model choice proxies into the workspace). Pre-fix it was
// readiness-blind: no phase anywhere — during a boot/refresh window the
// user selected with zero signal that the workspace was not ready, and
// a failed set reverted the choice with a generic toast (the action
// lost, post-failure only).
//
// The required behavior: the API's own `phase` vocabulary renders where
// the selection happens, pre-emptively. The store-and-apply arm rides
// the selector's optimistic model: a set that fails while the workspace
// is not ready is KEPT (not reverted) and applies when the workspace
// becomes ready — never a silent lost action.
//
// Born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run): pre-fix no
// phase rendered anywhere in the selector, and a failed set reset the
// optimistic model.

const mockModels = {
  models: [
    { id: "anthropic/claude-sonnet-4-5", providerID: "anthropic", name: "Claude Sonnet", tier: "paid", freeTier: false, selected: true, enabled: true },
    { id: "openai/gpt-4o", providerID: "openai", name: "GPT-4o", tier: "paid", freeTier: false, selected: false, enabled: true },
  ],
  currentModel: "anthropic/claude-sonnet-4-5",
};

vi.mock("../../api/workspaces", () => ({
  workspacesApi: {
    listModels: vi.fn(),
    setModel: vi.fn(),
    getStatus: vi.fn(),
  },
}));

vi.mock("../../hooks/useUserSettings", () => ({
  useUserSetting: vi.fn((_key: string, defaultValue: unknown) => defaultValue),
}));

import { workspacesApi } from "../../api/workspaces";

function wrapper({ children }: { children: React.ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
}

describe("ModelSelector — readiness-aware selection (#2446)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(workspacesApi.listModels).mockResolvedValue(mockModels);
    vi.mocked(workspacesApi.getStatus).mockResolvedValue({ phase: "Active" });
  });

  it("pin (missing-indicator): the phase renders where the selection happens, pre-emptively", async () => {
    vi.mocked(workspacesApi.getStatus).mockResolvedValue({ phase: "Resuming" });
    render(<ModelSelector workspaceId="ws-1" />, { wrapper });

    await screen.findByText("Claude Sonnet");
    const indicator = await screen.findByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Resuming");
    expect(indicator).toHaveTextContent("Resuming");
  });

  it("pin (lost-selection): a set that fails while not-ready is STORED (optimistic model kept) and applies when the workspace becomes ready", async () => {
    vi.mocked(workspacesApi.getStatus).mockResolvedValue({ phase: "Resuming" });
    vi.mocked(workspacesApi.setModel).mockRejectedValueOnce(
      new Error("model selection unavailable"),
    );
    render(<ModelSelector workspaceId="ws-1" />, { wrapper });

    await screen.findByText("Claude Sonnet");
    // Open + select: pre-fix the failure RESET the optimistic model (the
    // action lost, generic toast).
    fireEvent.click(screen.getByText("Claude Sonnet"));
    const option = await screen.findByText("GPT-4o");
    fireEvent.click(option);

    // The selection is visible immediately (optimistic).
    await waitFor(() => {
      expect(workspacesApi.setModel).toHaveBeenCalledWith("ws-1", "openai/gpt-4o");
    });
    // The set FAILED while not-ready — the choice must NOT be reverted:
    // the selector still reads the user's choice, never the stale server
    // value, and the phase is visible next to it.
    await waitFor(() => {
      expect(screen.getByTestId("workspace-readiness-indicator")).toBeInTheDocument();
    });
    expect(screen.getByText("GPT-4o")).toBeInTheDocument();

    // The workspace becomes ready → the stored selection applies.
    vi.mocked(workspacesApi.getStatus).mockResolvedValue({ phase: "Active" });
    await waitFor(
      () => {
        expect(workspacesApi.setModel).toHaveBeenCalledTimes(2);
        expect(workspacesApi.setModel).toHaveBeenLastCalledWith("ws-1", "openai/gpt-4o");
      },
      { timeout: 3000 },
    );
  });

  it("ready: no readiness indicator", async () => {
    render(<ModelSelector workspaceId="ws-1" />, { wrapper });
    await screen.findByText("Claude Sonnet");
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();
  });
});
