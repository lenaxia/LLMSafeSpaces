import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { PermissionPrompt } from "./PermissionPrompt";
import type { InputRequest } from "../../api/types";

// Issue #2446 — pin: the LOST-SELECTION shape at the permission picker.
//
// The permission reply is a selection flow that proxies into the
// workspace (POST /workspaces/:id/permission/:requestID/reply →
// resolveWorkspaceForAdapter). Pre-fix the picker was entirely
// readiness-blind: a reply during not-ready fired the doomed request,
// got the 503 {"error":"workspace not ready","phase",...}, and showed a
// bare error string — the phase was never visible, the action neither
// stored nor gated.
//
// The required behavior (the owner's fallback arm, gating): the reply is
// NOT allowed while the workspace is not ready — the actions are gated
// with the reason visible (the API's own `phase` vocabulary) — and they
// unlock when the workspace is ready.
//
// Born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run): pre-fix every
// reply button stayed enabled with no phase anywhere.

vi.mock("../../api/input", () => ({
  inputApi: {
    permissionReply: vi.fn().mockResolvedValue(undefined),
  },
}));

import { inputApi } from "../../api/input";
const mockReply = vi.mocked(inputApi.permissionReply);

const shellPermission: InputRequest = {
  id: "per_1",
  sessionId: "ses_1",
  kind: "permission",
  permission: "shell",
  patterns: ["rm -rf /workspace/node_modules"],
};

describe("PermissionPrompt — readiness-gated reply (#2446)", () => {
  const onResolved = vi.fn();

  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("pin (lost-selection + missing-indicator): while the workspace is not ready the replies are GATED with the phase visible — never a doomed 503", () => {
    render(
      <PermissionPrompt
        workspaceId="ws-1"
        request={shellPermission}
        onResolved={onResolved}
        workspacePhase="Resuming"
      />,
    );

    // The phase renders pre-emptively, in the API's own vocabulary.
    const indicator = screen.getByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Resuming");
    expect(indicator).toHaveTextContent("Resuming");

    // Every reply action is gated while not ready.
    expect(screen.getByRole("button", { name: "Allow once" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Allow always" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Deny" })).toBeDisabled();

    // The gate refuses the action even if the disabled state were
    // bypassed: the handler must not fire the request while gated.
    fireEvent.click(screen.getByRole("button", { name: "Allow once" }));
    expect(mockReply).not.toHaveBeenCalled();
  });

  it("ready: the replies unlock", async () => {
    render(
      <PermissionPrompt
        workspaceId="ws-1"
        request={shellPermission}
        onResolved={onResolved}
        workspacePhase="Active"
      />,
    );
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();

    fireEvent.click(screen.getByText("Allow once"));
    await waitFor(() => expect(mockReply).toHaveBeenCalledWith("ws-1", "per_1", "once", undefined));
    await waitFor(() => expect(onResolved).toHaveBeenCalled());
  });

  it("no phase supplied: legacy callers keep the ungated behavior", async () => {
    render(<PermissionPrompt workspaceId="ws-1" request={shellPermission} onResolved={onResolved} />);
    fireEvent.click(screen.getByText("Allow once"));
    await waitFor(() => expect(mockReply).toHaveBeenCalled());
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();
  });
});
