import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QuestionPrompt } from "./QuestionPrompt";
import type { InputRequest } from "../../api/types";

// Issue #2446 — pin: the LOST-SELECTION shape at the question picker.
//
// The question reply is a selection flow that proxies into the workspace
// (POST /workspaces/:id/question/:requestID/reply →
// resolveWorkspaceForAdapter). Pre-fix the picker was entirely
// readiness-blind: a submit during not-ready fired the doomed request,
// got the 503 {"error":"workspace not ready","phase",...}, and showed a
// bare error string — the phase was never visible and the action was
// neither stored nor gated.
//
// The required behavior (the owner's fallback arm, gating): the reply is
// NOT allowed while the workspace is not ready — the submit is gated
// with the reason visible (the API's own `phase` vocabulary) — and the
// user's selections stay selected so nothing is lost; the submit
// unlocks when the workspace is ready.
//
// Born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run): pre-fix the
// submit stayed enabled with no phase anywhere.

vi.mock("../../api/input", () => ({
  inputApi: {
    questionReply: vi.fn().mockResolvedValue(undefined),
    questionReject: vi.fn().mockResolvedValue(undefined),
    dismissInboxRecord: vi.fn().mockResolvedValue(undefined),
  },
}));

import { inputApi } from "../../api/input";
const mockReply = vi.mocked(inputApi.questionReply);

const singleQuestion: InputRequest = {
  id: "que_1",
  sessionId: "ses_1",
  kind: "question",
  header: "Choose language",
  question: "What programming language?",
  options: [
    { label: "Go", description: "Fast compiled" },
    { label: "Python", description: "Easy scripting" },
    { label: "Rust", description: "Memory safe" },
  ],
};

describe("QuestionPrompt — readiness-gated reply (#2446)", () => {
  const onResolved = vi.fn();

  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("pin (lost-selection + missing-indicator): while the workspace is not ready the submit is GATED with the phase visible; the selection is stored, nothing is lost", async () => {
    render(
      <QuestionPrompt
        workspaceId="ws-1"
        request={singleQuestion}
        onResolved={onResolved}
        workspacePhase="Resuming"
      />,
    );

    // The phase renders pre-emptively, in the API's own vocabulary —
    // before any attempt.
    const indicator = screen.getByTestId("workspace-readiness-indicator");
    expect(indicator).toHaveAttribute("data-phase", "Resuming");
    expect(indicator).toHaveTextContent("Resuming");

    // The user CAN make their selection (it is storable — nothing lost).
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    expect(screen.getByRole("button", { name: "Go" })).toHaveAttribute("aria-pressed", "true");

    // The submit is gated while not ready — never a doomed 503.
    const submit = screen.getByRole("button", { name: "Submit answers" });
    expect(submit).toBeDisabled();

    // The gate refuses the action even if the disabled state were
    // bypassed: the handler must not fire the request while gated.
    fireEvent.click(submit);
    expect(mockReply).not.toHaveBeenCalled();
  });

  it("ready: the submit unlocks — the stored selection applies", async () => {
    const user = userEvent.setup();
    render(
      <QuestionPrompt
        workspaceId="ws-1"
        request={singleQuestion}
        onResolved={onResolved}
        workspacePhase="Active"
      />,
    );
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Go" }));
    const submit = screen.getByRole("button", { name: "Submit answers" });
    expect(submit).not.toBeDisabled();
    await user.click(submit);
    await waitFor(() => {
      expect(mockReply).toHaveBeenCalledWith("ws-1", "que_1", [["Go"]]);
    });
  });

  it("no phase supplied: legacy callers keep the ungated behavior", () => {
    render(<QuestionPrompt workspaceId="ws-1" request={singleQuestion} onResolved={onResolved} />);
    fireEvent.click(screen.getByRole("button", { name: "Go" }));
    expect(screen.getByRole("button", { name: "Submit answers" })).not.toBeDisabled();
    expect(screen.queryByTestId("workspace-readiness-indicator")).not.toBeInTheDocument();
  });
});
