import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueueSection } from "./QueueSection";
import type { QueuedMessage } from "../../hooks/useMessageQueue";

function makeMsg(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "msg_test",
    text: "hello",
    status: "pending",
    sessionId: "ses_1",
    ...overrides,
  };
}

describe("QueueSection", () => {
  it("renders nothing when messages array is empty and not open", () => {
    const { container } = render(<QueueSection messages={[]} onRetry={vi.fn()} onDismiss={vi.fn()} isMobile={false} />);
    expect(container.innerHTML).toBe("");
  });

  it("renders pending messages as user-aligned chat bubbles", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "fix the bug" }), makeMsg({ id: "msg_2", text: "add tests" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("fix the bug")).toBeInTheDocument();
    expect(screen.getByText("add tests")).toBeInTheDocument();
  });

  // tsk-spatial-coach-picnics: a message queued behind a running turn
  // says so (the owner's sends waited 2 h 45 min with no indication).
  it("says a pending message is waiting behind the running turn", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "behind", waitingBehindTurn: true }), makeMsg({ id: "msg_2", text: "plain" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getAllByTestId("queue-waiting-behind-turn")).toHaveLength(1);
    expect(screen.getByText(/Waiting behind a running turn/)).toBeInTheDocument();
  });

  it("renders error messages with line-through text", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    const el = screen.getByText("hello");
    expect(el.closest("p")?.className).toContain("line-through");
  });

  it("shows retry button on error messages", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
  });

  it("shows dismiss button on error messages", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  // tsk-windy-spectacle-speeds: a queued message can be dismissed in
  // every state (the server withdraws it everywhere); retry is offered
  // only where it does something.
  it("offers Dismiss but not Retry on a plain pending message", () => {
    render(
      <QueueSection
        messages={[makeMsg()]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  it("retry click calls onRetry with message id", async () => {
    const user = userEvent.setup();
    const onRetry = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={onRetry}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    await user.click(screen.getByLabelText("Retry"));
    expect(onRetry).toHaveBeenCalledWith("msg_test");
  });

  it("dismiss click calls onDismiss with message id", async () => {
    const user = userEvent.setup();
    const onDismiss = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "failed" })]}
        onRetry={vi.fn()}
        onDismiss={onDismiss}
        isMobile={false}
      />,
    );
    await user.click(screen.getByLabelText("Dismiss"));
    expect(onDismiss).toHaveBeenCalledWith("msg_test");
  });

  it("shows queued count in toggle button", () => {
    render(
      <QueueSection
        messages={[makeMsg({ text: "first" }), makeMsg({ id: "msg_2", text: "second" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("2 messages queued")).toBeInTheDocument();
  });

  it("auto-closes drawer when messages are cleared", async () => {
    const { rerender } = render(
      <QueueSection
        messages={[makeMsg()]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("1 message queued")).toBeInTheDocument();

    rerender(
      <QueueSection
        messages={[]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );

    expect(screen.queryByText(/queued/)).not.toBeInTheDocument();
  });
});

describe("QueueSection display contract (TUI parity)", () => {
  // In-flight entries (delivering/verifying) never reach this component:
  // useMessageQueue filters them out of displayed state — a message the
  // agent is processing belongs to the conversation, not the queue. The
  // type no longer carries those statuses; pending and error are the
  // only renderable states.
  it("renders pending entries as plain queued bubbles", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "pending", text: "waiting" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText("waiting")).toBeInTheDocument();
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
  });

  it("renders error entries with retry affordance", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", text: "failed send", error: "agent unreachable" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByText(/Failed to send: agent unreachable/)).toBeInTheDocument();
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });
});

// tsk-windy-spectacle-speeds: the owner saw entries the server was still
// retrying (pending, lastError) and entries waiting behind a wedged turn
// rendered as failed, with actions that could not work.
describe("QueueSection states match the server", () => {
  it("waiting behind a running turn: labelled so, not failed; Dismiss only", () => {
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, retryError: "transient delivery failure: context deadline exceeded" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-waiting-behind-turn")).toHaveTextContent("Waiting behind a running turn");
    expect(screen.queryByTestId("queue-state-failed")).not.toBeInTheDocument();
    expect(screen.getByText("hello").className).not.toContain("line-through");
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  it("retrying (pending with a lastError): not failed; Retry now and Dismiss", async () => {
    const user = userEvent.setup();
    const onRetry = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ retryError: "transient delivery failure: context deadline exceeded" })]}
        onRetry={onRetry}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-state-retrying")).toHaveTextContent("retrying automatically");
    expect(screen.queryByTestId("queue-state-failed")).not.toBeInTheDocument();
    await user.click(screen.getByLabelText("Retry"));
    expect(onRetry).toHaveBeenCalledWith("msg_test");
    expect(screen.getByLabelText("Retry")).toHaveTextContent("Retry now");
  });

  it("failed only for real error entries", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", error: "retry bound reached" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-state-failed")).toHaveTextContent("Failed to send: retry bound reached");
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
  });

  it("a stuck-session notice offers Stop", async () => {
    const user = userEvent.setup();
    const onStop = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, notice: "The session is stuck. Stop the session first, then retry.", suggestStop: true })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        onStop={onStop}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-notice")).toHaveTextContent("The session is stuck");
    await user.click(screen.getByLabelText("Stop session"));
    expect(onStop).toHaveBeenCalled();
  });

  // Review r1: the owner's wedge (pending + blockedByInFlight + lastError
  // behind a long-held session) must surface the Stop remedy without
  // the user first trying a Retry.
  it("stuck behind a long-running delivery: says so and offers Stop session + Dismiss, no Retry", async () => {
    const user = userEvent.setup();
    const onStop = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, waitingForMs: 15 * 60 * 1000, retryError: "transient delivery failure: context deadline exceeded" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        onStop={onStop}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-state-stuck")).toHaveTextContent("stuck behind a running turn");
    expect(screen.queryByTestId("queue-waiting-behind-turn")).not.toBeInTheDocument();
    expect(screen.queryByTestId("queue-state-failed")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
    await user.click(screen.getByLabelText("Stop session"));
    expect(onStop).toHaveBeenCalled();
  });

  it("a short wait behind a turn is not stuck", () => {
    render(
      <QueueSection messages={[makeMsg({ waitingBehindTurn: true, waitingForMs: 30 * 1000 })]} onRetry={vi.fn()} onDismiss={vi.fn()} onStop={vi.fn()} isMobile={false} />,
    );
    expect(screen.getByTestId("queue-waiting-behind-turn")).toBeInTheDocument();
    expect(screen.queryByLabelText("Stop session")).not.toBeInTheDocument();
  });

  it("no Stop button without a stop notice", () => {
    render(
      <QueueSection messages={[makeMsg({ waitingBehindTurn: true })]} onRetry={vi.fn()} onDismiss={vi.fn()} onStop={vi.fn()} isMobile={false} />,
    );
    expect(screen.queryByLabelText("Stop session")).not.toBeInTheDocument();
  });
});
