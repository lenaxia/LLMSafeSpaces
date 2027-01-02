// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { BedrockModelPicker } from "./BedrockModelPicker";

const mockCandidateModels = vi.fn();

vi.mock("../../api/policies", () => ({
  bedrockPoliciesApi: {
    candidateModels: (orgId: string) => mockCandidateModels(orgId),
  },
}));

beforeEach(() => {
  vi.clearAllMocks();
});

describe("BedrockModelPicker", () => {
  it("shows a loading state before the candidate list resolves", () => {
    mockCandidateModels.mockReturnValue(new Promise(() => {})); // never resolves
    render(<BedrockModelPicker orgId="org-1" selected={[]} onChange={vi.fn()} />);
    expect(screen.getByText(/Loading Bedrock models/)).toBeInTheDocument();
  });

  it("renders nothing when the candidate list is empty", async () => {
    mockCandidateModels.mockResolvedValue({ candidates: [], restricted: false });
    const { container } = render(<BedrockModelPicker orgId="org-1" selected={[]} onChange={vi.fn()} />);
    await waitFor(() => expect(mockCandidateModels).toHaveBeenCalledWith("org-1"));
    expect(container.firstChild).toBeNull();
  });

  it("renders nothing on a fetch error (stays quiet, like BedrockStatusPanel)", async () => {
    mockCandidateModels.mockRejectedValue(new Error("boom"));
    const { container } = render(<BedrockModelPicker orgId="org-1" selected={[]} onChange={vi.fn()} />);
    await waitFor(() => expect(mockCandidateModels).toHaveBeenCalled());
    expect(container.firstChild).toBeNull();
  });

  it("renders a checkbox per candidate, checked per the selected prop", async () => {
    mockCandidateModels.mockResolvedValue({
      candidates: ["us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"],
      allowedSubset: ["us.anthropic.claude-sonnet-5-5"],
      restricted: true,
    });
    render(
      <BedrockModelPicker
        orgId="org-1"
        selected={["us.anthropic.claude-sonnet-5-5"]}
        onChange={vi.fn()}
      />
    );
    await waitFor(() => expect(screen.getByText("us.anthropic.claude-sonnet-5-5")).toBeInTheDocument());
    expect(screen.getByText("us.anthropic.claude-opus-5-5")).toBeInTheDocument();

    const checked = screen.getByLabelText("us.anthropic.claude-sonnet-5-5") as HTMLInputElement;
    const unchecked = screen.getByLabelText("us.anthropic.claude-opus-5-5") as HTMLInputElement;
    expect(checked.checked).toBe(true);
    expect(unchecked.checked).toBe(false);
  });

  it("calls onChange with the model added when a candidate is checked", async () => {
    mockCandidateModels.mockResolvedValue({
      candidates: ["us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"],
      restricted: false,
    });
    const onChange = vi.fn();
    render(<BedrockModelPicker orgId="org-1" selected={[]} onChange={onChange} />);
    await waitFor(() => expect(screen.getByLabelText("us.anthropic.claude-sonnet-5-5")).toBeInTheDocument());

    fireEvent.click(screen.getByLabelText("us.anthropic.claude-sonnet-5-5"));
    expect(onChange).toHaveBeenCalledWith(["us.anthropic.claude-sonnet-5-5"]);
  });

  it("calls onChange with the model removed when a selected candidate is unchecked", async () => {
    mockCandidateModels.mockResolvedValue({
      candidates: ["us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"],
      allowedSubset: ["us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"],
      restricted: true,
    });
    const onChange = vi.fn();
    render(
      <BedrockModelPicker
        orgId="org-1"
        selected={["us.anthropic.claude-sonnet-5-5", "us.anthropic.claude-opus-5-5"]}
        onChange={onChange}
      />
    );
    await waitFor(() => expect(screen.getByLabelText("us.anthropic.claude-sonnet-5-5")).toBeInTheDocument());

    fireEvent.click(screen.getByLabelText("us.anthropic.claude-sonnet-5-5"));
    expect(onChange).toHaveBeenCalledWith(["us.anthropic.claude-opus-5-5"]);
  });
});
