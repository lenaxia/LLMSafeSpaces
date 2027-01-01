/**
 * tsk-valiant-papaya-rushes: the card is never a dead end. A duplicate
 * reply (200 already_answered), a 404 (the ask is no longer pending), or a
 * 409 dismissed closes the card with a notice; a retryable error keeps it.
 */
import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { QuestionPrompt } from "./QuestionPrompt";
import { PermissionPrompt } from "./PermissionPrompt";
import { ToastProvider } from "../../providers/ToastProvider";
import { ApiClientError } from "../../api/client";
import type { InputRequest } from "../../api/types";

vi.mock("../../api/input", () => ({
  inputApi: {
    questionReply: vi.fn().mockResolvedValue(undefined),
    questionReject: vi.fn().mockResolvedValue(undefined),
    dismissInboxRecord: vi.fn().mockResolvedValue(undefined),
    permissionReply: vi.fn().mockResolvedValue(undefined),
  },
}));

import { inputApi } from "../../api/input";
const mockReply = vi.mocked(inputApi.questionReply);
const mockReject = vi.mocked(inputApi.questionReject);
const mockDismissInbox = vi.mocked(inputApi.dismissInboxRecord);
const mockPermReply = vi.mocked(inputApi.permissionReply);

const question: InputRequest = {
  id: "que_1",
  sessionId: "ses_1",
  kind: "question",
  header: "Deploy",
  question: "Ship it?",
  options: [{ label: "Yes", description: "" }],
};

const permission: InputRequest = {
  id: "per_1",
  sessionId: "ses_1",
  kind: "permission",
  permission: "bash",
  patterns: ["ls"],
};

function renderQuestion(onResolved: () => void, request: InputRequest & { whileAway?: boolean } = question) {
  return render(
    <ToastProvider>
      <QuestionPrompt workspaceId="ws-1" request={request} onResolved={onResolved} />
    </ToastProvider>,
  );
}

function submit() {
  fireEvent.click(screen.getByRole("button", { name: "Yes" }));
  fireEvent.click(screen.getByText("Submit answers"));
}

describe("QuestionPrompt — closed asks close the card", () => {
  beforeEach(() => { vi.clearAllMocks(); });

  it("a duplicate reply shows 'Already answered' and closes the card", async () => {
    mockReply.mockResolvedValueOnce({
      status: "already_answered", clientMessageID: "inbox-que_1-answer", messageID: "m1", duplicate: true,
    });
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    submit();
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText(/Already answered/)).toBeInTheDocument();
  });

  it("a queued late answer closes the card without the already-answered notice", async () => {
    mockReply.mockResolvedValueOnce({ status: "queued", clientMessageID: "inbox-que_1-answer", messageID: "m1" });
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    submit();
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.queryByText(/Already answered/)).not.toBeInTheDocument();
  });

  it("a 404 on reply says the question is no longer pending and closes the card", async () => {
    mockReply.mockRejectedValueOnce(new ApiClientError(404, { error: "no pending input request" }));
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    submit();
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText("This question is no longer pending.")).toBeInTheDocument();
  });

  it("a 404 on the ✕ (reject) closes the card instead of leaving a dead end", async () => {
    mockReject.mockRejectedValueOnce(new ApiClientError(404, { error: "no pending input request" }));
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    fireEvent.click(screen.getByText("Dismiss"));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText("This question is no longer pending.")).toBeInTheDocument();
  });

  it("a 404 on the inbox dismiss (while-away card) closes the card", async () => {
    mockDismissInbox.mockRejectedValueOnce(new ApiClientError(404, { error: "no pending inbox record" }));
    const onResolved = vi.fn();
    renderQuestion(onResolved, { ...question, whileAway: true });
    fireEvent.click(screen.getByText("Dismiss"));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(mockDismissInbox).toHaveBeenCalledWith("ws-1", "ses_1", "que_1");
  });

  it("a 409 dismissed on reply closes the card", async () => {
    mockReply.mockRejectedValueOnce(new ApiClientError(409, { error: "this prompt was dismissed", code: "dismissed" }));
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    submit();
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText("This question was already dismissed.")).toBeInTheDocument();
  });

  it("a retryable error (503, or the agentd-unreachable 409) keeps the card with the error", async () => {
    mockReply.mockRejectedValueOnce(new ApiClientError(503, { error: "input pending set unknown" }));
    const onResolved = vi.fn();
    renderQuestion(onResolved);
    submit();
    await waitFor(() => expect(screen.getByText("input pending set unknown")).toBeInTheDocument());
    expect(onResolved).not.toHaveBeenCalled();
  });

  it("closes the card even with no toast provider mounted", async () => {
    mockReply.mockRejectedValueOnce(new ApiClientError(404, { error: "gone" }));
    const onResolved = vi.fn();
    render(<QuestionPrompt workspaceId="ws-1" request={question} onResolved={onResolved} />);
    submit();
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
  });
});

describe("PermissionPrompt — closed asks close the card", () => {
  beforeEach(() => { vi.clearAllMocks(); });

  function renderPermission(onResolved: () => void) {
    return render(
      <ToastProvider>
        <PermissionPrompt workspaceId="ws-1" request={permission} onResolved={onResolved} />
      </ToastProvider>,
    );
  }

  it("a duplicate decision shows 'Already answered' and closes the card", async () => {
    mockPermReply.mockResolvedValueOnce({ status: "already_answered", duplicate: true });
    const onResolved = vi.fn();
    renderPermission(onResolved);
    fireEvent.click(screen.getByRole("button", { name: /once/i }));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText(/Already answered/)).toBeInTheDocument();
  });

  it("a 404 says the request is no longer pending and closes the card", async () => {
    mockPermReply.mockRejectedValueOnce(new ApiClientError(404, { error: "no pending input request" }));
    const onResolved = vi.fn();
    renderPermission(onResolved);
    fireEvent.click(screen.getByRole("button", { name: /once/i }));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(screen.getByText("This request is no longer pending.")).toBeInTheDocument();
  });
});
