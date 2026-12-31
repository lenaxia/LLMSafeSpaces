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
    expect(screen.getByText(/Waiting for the running turn/)).toBeInTheDocument();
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

  it("does not show retry/dismiss on pending messages", () => {
    render(
      <QueueSection
        messages={[makeMsg()]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.queryByLabelText("Retry")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Dismiss")).not.toBeInTheDocument();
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
    expect(screen.getByText("agent unreachable")).toBeInTheDocument();
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
    expect(screen.getByLabelText("Dismiss")).toBeInTheDocument();
  });

  // #2761: a wedged turn surfaces instead of silently re-polling.
  it("shows the stuck-turn banner with the local time and a Stop that calls the handler", async () => {
    const since = new Date(Date.now() - 30 * 60 * 1000);
    const onStop = vi.fn();
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, blockedReason: "turn_in_flight", turnStartedAt: since.toISOString() })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
        onStop={onStop}
      />,
    );
    const banner = screen.getByTestId("stuck-turn-banner");
    expect(banner).toHaveAttribute("role", "alert");
    const time = since.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    expect(banner).toHaveTextContent(`Turn stuck since ${time} — Stop?`);
    await userEvent.click(screen.getByRole("button", { name: "Stop stuck turn" }));
    expect(onStop).toHaveBeenCalledTimes(1);
  });

  it("renders the stuck-turn banner without a button when no Stop handler is given", () => {
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, blockedReason: "turn_stalled", blockedSince: new Date().toISOString() })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("stuck-turn-banner")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Stop stuck turn" })).not.toBeInTheDocument();
  });

  it("no stuck-turn banner for a recently blocked entry", () => {
    render(
      <QueueSection
        messages={[makeMsg({ waitingBehindTurn: true, blockedSince: new Date().toISOString() })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
        onStop={vi.fn()}
      />,
    );
    expect(screen.queryByTestId("stuck-turn-banner")).not.toBeInTheDocument();
  });

  it("renders a dead-letter marker with lastError as its title", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "error", deadLetter: true, error: "dead-letter: 5 attempts" })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    const marker = screen.getByTestId("queue-dead-letter");
    expect(marker).toHaveTextContent("Not delivered (dead-letter)");
    expect(marker).toHaveAttribute("title", "dead-letter: 5 attempts");
    expect(screen.getByLabelText("Retry")).toBeInTheDocument();
  });

  it("marks a dead-lettered entry the workspace still holds", () => {
    render(
      <QueueSection
        messages={[makeMsg({ status: "pending", deadLetter: true })]}
        onRetry={vi.fn()}
        onDismiss={vi.fn()}
        isMobile={false}
      />,
    );
    expect(screen.getByTestId("queue-dead-letter-held")).toHaveTextContent("the workspace still holds this message");
  });

  it("renders retry counters and the next-attempt countdown", () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-31T12:00:00Z"));
    try {
      render(
        <QueueSection
          messages={[
            makeMsg({ id: "a", waitingBehindTurn: true, retryInfo: { blockedPasses: 3, nextAttemptAt: "2026-12-31T12:00:42Z" } }),
            makeMsg({ id: "b", retryInfo: { attempts: 1, transientFails: 1 } }),
          ]}
          onRetry={vi.fn()}
          onDismiss={vi.fn()}
          isMobile={false}
        />,
      );
      const labels = screen.getAllByTestId("queue-retry-info").map((e) => e.textContent);
      expect(labels).toEqual(["waiting · retry 3 · next 0:42", "pending · retry 2"]);
    } finally {
      vi.useRealTimers();
    }
  });
});
