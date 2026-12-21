import { describe, it, expect, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { ChatHistoryErrorBanner } from "./ChatHistoryErrorBanner";
import { ApiClientError } from "../../api/client";

// Issue #2446 — pin: the MISSING-INDICATOR shape at the post-failure arm.
//
// The banner is the exact surface the issue names ("the only feedback is
// the post-failure error banner"). The API's 503 body carries the
// readiness truth — {"error":"workspace not ready","phase","retryAfter"}
// (proxy_adapter_crosscutting.go:59) — and pre-fix the banner DISCARDED
// both fields: it read only `reason` (a key NO producer emits on these
// routes) and rendered the destructive generic arm. The phase vocabulary
// never reached the user, even after the failure.
//
// The required behavior: the banner renders the API's own `phase` (the
// readiness indicator, wherever the failure arm is the only surface
// left) and the retryAfter, in the recovering arm's visual language —
// the workspace is coming back, not broken.
//
// Born RED on the pre-fix tree (worklogs/NNNN_2026-12-21_
// 2446-readiness-aware-selection.md records the A/B run): pre-fix the
// phase rendered nowhere in the banner.

describe("ChatHistoryErrorBanner — the 503 readiness arm (#2446)", () => {
  it("pin (missing-indicator): the 503 workspace-not-ready body renders the phase + retryAfter in the recovering arm", () => {
    const err = new ApiClientError(503, {
      error: "workspace not ready",
      phase: "Resuming",
      retryAfter: 10,
    });
    const onRetry = vi.fn();
    render(<ChatHistoryErrorBanner error={err} onRetry={onRetry} />);

    // The phase, verbatim in the API's own vocabulary.
    const phase = screen.getByTestId("workspace-readiness-phase");
    expect(phase).toHaveTextContent("Resuming");
    // The retry hint the API sent.
    expect(screen.getByText(/retry in 10s/i)).toBeInTheDocument();
    // The recovering visual language (the workspace is coming back) —
    // the yellow arm, not the destructive one.
    expect(screen.getByText(/workspace is resuming/i)).toBeInTheDocument();
    // Retry still offered.
    const retryBtn = screen.getByRole("button", { name: /retry/i });
    fireEvent.click(retryBtn);
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("the 503 WITHOUT a phase body keeps the generic destructive banner", () => {
    const err = new ApiClientError(503, { error: "workspace not ready" });
    render(<ChatHistoryErrorBanner error={err} onRetry={() => {}} />);
    expect(screen.queryByTestId("workspace-readiness-phase")).not.toBeInTheDocument();
    expect(screen.getByText("Chat history unavailable")).toBeInTheDocument();
  });
});
