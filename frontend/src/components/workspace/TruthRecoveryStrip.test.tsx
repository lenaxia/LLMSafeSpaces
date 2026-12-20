// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { TruthRecoveryStrip } from "./TruthRecoveryStrip";

// TruthRecoveryStrip.test.tsx — the recovery indication's render pins
// (the 2026-12-20 storm's owner directive: taking time to recover is
// fine, SILENCE is not). The strip renders ONLY while the workspace is
// recovering — the #1686 lesson (a permanent line trains users to
// ignore the safety banner).

describe("TruthRecoveryStrip", () => {
  it("renders the recovering banner with the remaining count while draining", () => {
    render(<TruthRecoveryStrip recovering unknownFresh={768} />);
    const strip = screen.getByTestId("truth-recovery-strip");
    expect(strip).toBeInTheDocument();
    expect(strip.textContent).toContain("recovering from a fault");
    expect(strip.textContent).toContain("768 remaining");
    expect(strip.textContent).toContain("Busy badges may be stale");
  });

  it("renders nothing when the workspace is not recovering (the #1686 rule)", () => {
    const { container } = render(<TruthRecoveryStrip recovering={false} unknownFresh={0} />);
    expect(container.querySelector('[data-testid="truth-recovery-strip"]')).toBeNull();
  });

  it("renders without a count when the fresh count is not carried", () => {
    render(<TruthRecoveryStrip recovering />);
    const strip = screen.getByTestId("truth-recovery-strip");
    expect(strip.textContent).toContain("recovering from a fault");
    expect(strip.textContent).not.toContain("remaining");
  });
});
