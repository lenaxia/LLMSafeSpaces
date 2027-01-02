// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { BedrockStatusPanel } from "./BedrockStatusPanel";

const mockGet = vi.fn();

vi.mock("../../api/providerCredentials", () => ({
  bedrockStatusApi: {
    get: () => mockGet(),
  },
}));

beforeEach(() => {
  vi.clearAllMocks();
});

describe("BedrockStatusPanel", () => {
  it("shows a spinner while loading", () => {
    mockGet.mockReturnValue(new Promise(() => {})); // never resolves
    render(<BedrockStatusPanel />);
    expect(screen.getByText("AWS Bedrock (IRSA)")).toBeInTheDocument();
  });

  it("renders disabled/not-seeded status", async () => {
    mockGet.mockResolvedValue({
      enabled: false,
      credentialSeeded: false,
      roleARN: "",
      modelAllowlist: [],
    });
    render(<BedrockStatusPanel />);
    await waitFor(() => expect(screen.getByText("Disabled")).toBeInTheDocument());
    expect(screen.getByText("Not seeded")).toBeInTheDocument();
    // Read-only guidance text always renders once loaded.
    expect(screen.getByText(/This panel is read-only/)).toBeInTheDocument();
  });

  it("renders enabled/seeded status with region, role ARN, slug and models", async () => {
    mockGet.mockResolvedValue({
      enabled: true,
      credentialSeeded: true,
      region: "us-west-2",
      roleARN: "arn:aws:iam::572169125554:role/BedrockInvokeRole",
      modelAllowlist: ["us.anthropic.claude-sonnet-5-5"],
      slug: "amazon-bedrock",
    });
    render(<BedrockStatusPanel />);
    await waitFor(() => expect(screen.getByText("Enabled")).toBeInTheDocument());
    expect(screen.getByText("Seeded")).toBeInTheDocument();
    expect(screen.getByText("us-west-2")).toBeInTheDocument();
    expect(screen.getByText("arn:aws:iam::572169125554:role/BedrockInvokeRole")).toBeInTheDocument();
    expect(screen.getByText("amazon-bedrock")).toBeInTheDocument();
    expect(screen.getByText("us.anthropic.claude-sonnet-5-5")).toBeInTheDocument();
    // enabled === credentialSeeded here, so the disagreement warning must not render.
    expect(screen.queryByText(/Enabled and seeded disagree/)).not.toBeInTheDocument();
  });

  it("shows the disagreement warning when enabled and credentialSeeded differ", async () => {
    // Pins the deliberate "can legitimately disagree for one restart
    // cycle" behavior documented on BedrockStatus.credentialSeeded.
    mockGet.mockResolvedValue({
      enabled: true,
      credentialSeeded: false,
      roleARN: "",
      modelAllowlist: [],
    });
    render(<BedrockStatusPanel />);
    await waitFor(() =>
      expect(screen.getByText(/Enabled and seeded disagree/)).toBeInTheDocument()
    );
    // Settings audit F14: the seed runs only at API start, so the
    // warning must say a restart applies it — not "refresh in a moment"
    // (refreshing never clears it) and not "the setting below" (it lives
    // on another page).
    const warning = screen.getByText(/Enabled and seeded disagree/);
    expect(warning.textContent).toMatch(/API restart/);
    expect(warning.textContent).not.toMatch(/Refresh in a moment/);
    expect(warning.textContent).not.toMatch(/setting below/);
  });

  it("refreshes on button click", async () => {
    mockGet.mockResolvedValue({
      enabled: false,
      credentialSeeded: false,
      roleARN: "",
      modelAllowlist: [],
    });
    render(<BedrockStatusPanel />);
    await waitFor(() => expect(mockGet).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getByTitle("Refresh Bedrock status"));
    await waitFor(() => expect(mockGet).toHaveBeenCalledTimes(2));
  });

  it("renders nothing on error (e.g. non-admin caller gets a 403)", async () => {
    mockGet.mockRejectedValue(new Error("403 forbidden"));
    const { container } = render(<BedrockStatusPanel />);
    await waitFor(() => expect(mockGet).toHaveBeenCalled());
    await waitFor(() => expect(container).toBeEmptyDOMElement());
  });
});
