import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { render } from "../../test/utils";
import { MessageBubble } from "./MessageBubble";
import { MessageList } from "./MessageList";
import { transformHistory } from "../../api/messages";
import type { Message } from "../../api/types";

// B2 — typed-failure fidelity, the L4 render arm (docs/
// harness-behavior-contract.md §2.9): "a failed turn renders the failure
// marker + verbatim reason; a zero-part turn NEVER renders as a normal
// completion; partial content renders with the marker; `ErrCodeAborted`
// renders as aborted, never overwritten".
//
// The IC-1 failure frame (the 2026-12-13 zero-part turns): the provider
// rejected every generation, the transcript rendered four completed-empty
// turns in a row, and the verbatim `429 "No deployments available"` lived
// only in sidecar logs — empty failure overlays, none diagnosable from
// the session surface. These pins hold the render seam's last line: the
// envelope (error.code + verbatim message) the backend classifier
// attaches (pkg/session/turnfailure.go) must RENDER, and the zero-part
// shape must never pass for a clean completion — not even when the
// envelope is missing (upstream drift): the render seam owns its own
// translation and marks the shape itself.
//
// Dedicated frontend pins (the rev-2 coverage audit): the pre-existing
// matches were incidental (MessageBubble.test.tsx's copy-text arms,
// messages.test.ts's threading arms) — no arm pinned the RENDER of the
// failure envelope or the zero-part rule.

const FIXED_NOW = new Date("2024-06-15T12:00:00Z").getTime();

vi.mock("../../hooks/useNow", () => ({
  useNow: () => FIXED_NOW,
}));

// The IC-1 wire shape: a zero-part assistant turn carrying the
// provider_error envelope with the VERBATIM provider reason.
const ZERO_PART_WIRE = [
  { id: "msg_u1", type: "user", parts: [{ type: "text", text: "run the build" }] },
  {
    id: "msg_fail",
    type: "assistant",
    createdAt: "2026-12-13T07:20:00.000Z",
    parts: [],
    error: { code: "provider_error", message: '429 "No deployments available for selected model"' },
  },
];

describe("B2 render arm — the failure envelope renders (MessageBubble)", () => {
  it("a zero-part turn carrying provider_error renders the failure marker + VERBATIM reason — never a normal completion", () => {
    // The full chain: served contract history → transformHistory → the
    // rendered bubble. Pre-fix the translation DROPPED the zero-part
    // turn (the silent-gap shape) and the Message type carried no
    // envelope — the turn never rendered at all.
    const messages = transformHistory(ZERO_PART_WIRE);
    const failed = messages.find((m) => m.id === "msg_fail")!;
    render(<MessageBubble message={failed} />);

    const marker = screen.getByTestId("turn-failure");
    expect(marker).toBeVisible();
    expect(marker.textContent).toContain("Turn failed");
    // The verbatim reason — the diagnosis the 2026-12-13 incident lost.
    expect(marker.textContent).toContain('429 "No deployments available for selected model"');
    // And the turn renders NO clean completion: no marker, no transcript
    // row that reads as an empty-but-finished reply.
  });

  it("ErrCodeAborted renders as ABORTED, never overwritten — even on the zero-part shape", () => {
    // pkg/session.AttachTurnFailure preserves an existing envelope (the
    // abort marker must never be overwritten by the zero-part repair —
    // turnfailure.go). The render arm holds the same rule: the label
    // keys on the envelope's code, so an aborted turn renders "Turn
    // aborted", never provider-failure language.
    const messages = transformHistory([
      {
        id: "msg_u2",
        type: "user",
        parts: [{ type: "text", text: "stop" }],
      },
      {
        id: "msg_abort",
        type: "assistant",
        parts: [],
        error: { code: "aborted", message: "assistant turn aborted" },
      },
    ]);
    const aborted = messages.find((m) => m.id === "msg_abort")!;
    // The envelope survived the translation untouched (never overwritten).
    expect(aborted.error).toEqual({ code: "aborted", message: "assistant turn aborted" });
    render(<MessageBubble message={aborted} />);
    const marker = screen.getByTestId("turn-failure");
    expect(marker.textContent).toContain("Stopped"); // design 0081 §3B label
    expect(marker.textContent).toContain("assistant turn aborted");
    // The provider-failure label must NOT appear for an aborted turn.
    expect(marker.textContent).not.toContain("Turn failed");
  });

  it("a zero-part turn with NO envelope (upstream drift) still never renders as a normal completion — the canonical marker renders", () => {
    // The drift defense: post-#2313 the adapters always mark the
    // zero-part shape; if the envelope is missing anyway, the render
    // seam's own translation marks it (mirroring the ONE classifier's
    // canonical reason) so the turn cannot pass for a clean completion.
    const messages = transformHistory([
      { id: "msg_drift", type: "assistant", parts: [], createdAt: "2026-12-13T07:21:00.000Z" },
    ]);
    expect(messages).toHaveLength(1);
    expect(messages[0]!.error).toEqual({
      code: "empty_completion", // design 0081 §3B
      message: "generation produced no content (empty assistant turn)",
    });
    render(<MessageBubble message={messages[0]!} />);
    const marker = screen.getByTestId("turn-failure");
    expect(marker).toBeVisible();
    expect(marker.textContent).toContain("generation produced no content (empty assistant turn)");
  });

  it("partial content renders WITH the marker (the partial-stream death shape keeps both)", () => {
    const messages = transformHistory([
      {
        id: "msg_partial",
        type: "assistant",
        parts: [{ type: "text", text: "The build started and then" }],
        error: { code: "provider_error", message: "generation ended early — stream broke mid-turn" },
      },
    ]);
    render(<MessageBubble message={messages[0]!} />);
    // The partial content is preserved...
    expect(screen.getByText(/The build started and then/)).toBeVisible();
    // ...AND the structured failure marker renders beside it.
    const marker = screen.getByTestId("turn-failure");
    expect(marker.textContent).toContain("Turn failed");
    expect(marker.textContent).toContain("generation ended early — stream broke mid-turn");
  });

  it("a healthy completed turn renders NO failure marker (no over-marking)", () => {
    const msg: Message = { id: "m_ok", role: "assistant", parts: [{ type: "text", text: "Build passed." }] };
    render(<MessageBubble message={msg} />);
    expect(screen.getByText("Build passed.")).toBeVisible();
    expect(screen.queryByTestId("turn-failure")).not.toBeInTheDocument();
  });
});

describe("B2 render arm — the transcript view (MessageList)", () => {
  it("the zero-part failed turn renders BETWEEN its neighbors — never a silent gap, never a clean completion", () => {
    const messages = transformHistory(ZERO_PART_WIRE);
    render(<MessageList messages={messages} />);
    // The user's send renders...
    expect(screen.getByText("run the build")).toBeVisible();
    // ...and the turn that ANSWERED it renders the failure marker with
    // the verbatim reason — the session surface is diagnosable.
    const marker = screen.getByTestId("turn-failure");
    expect(marker).toBeVisible();
    expect(marker.textContent).toContain('429 "No deployments available for selected model"');
  });
});

// Design 0081 §3B: every outcome in the closed vocabulary renders its own
// label and recovery hint — an abort never reads as a failure, and an
// empty completion never as a provider error.
describe("outcome taxonomy render arm", () => {
  it.each([
    ["aborted", "Stopped", /send a message to continue/i],
    ["aborted_system", "Interrupted by a platform restart", /continue/i],
    ["interrupted_awaiting_input", "Interrupted while waiting for your answer", /answer the question/i],
    ["empty_completion", "The model returned no content", /retry/i],
    ["provider_error", "Turn failed", /retry/i],
    ["provider_timeout", "The model provider did not respond in time", /deadline/i],
  ])("%s → %s + its recovery hint", (code, label, hint) => {
    render(<MessageBubble message={{ id: "m-" + code, role: "assistant", parts: [], error: { code, message: "why" } }} />);
    const marker = screen.getByTestId("turn-failure");
    expect(marker).toHaveAttribute("data-outcome", code);
    expect(marker.textContent).toContain(label);
    expect(screen.getByTestId("turn-failure-hint").textContent).toMatch(hint);
  });

  it("provider_policy_refusal shows the provider's own text and the switch-model / new-session hint — never 'send again'", () => {
    const refusal = "validationException: cyber_policy: This request has been flagged for potentially high-risk cyber activity";
    render(<MessageBubble message={{ id: "m-policy", role: "assistant", parts: [], error: { code: "provider_policy_refusal", message: refusal } }} />);
    const marker = screen.getByTestId("turn-failure");
    expect(marker).toHaveAttribute("data-outcome", "provider_policy_refusal");
    expect(marker.textContent).toContain("The provider refused this request");
    expect(marker.textContent).toContain(refusal);
    const hint = screen.getByTestId("turn-failure-hint").textContent ?? "";
    expect(hint).toMatch(/switch to a different model/i);
    expect(hint).toMatch(/start a new session/i);
    expect(hint).not.toMatch(/send your message again to retry/i);
  });
});
