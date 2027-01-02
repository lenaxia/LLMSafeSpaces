// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi, beforeEach } from "vitest";
import type { ImageFactoryAdminBuild, ImageFactoryHealth } from "../../api/imageFactoryAdmin";
import { ImageFactoryHealthPanel } from "./ImageFactoryHealthPanel";

const mockGetHealth = vi.fn();
const mockListBuilds = vi.fn();
vi.mock("../../api/imageFactoryAdmin", () => ({
  imageFactoryAdminApi: {
    getHealth: (refresh?: boolean) => mockGetHealth(refresh),
    listBuilds: (limit?: number) => mockListBuilds(limit),
  },
}));

const okHealth: ImageFactoryHealth = {
  provider: "codebuild-ecr",
  explicit: true,
  probe: { ok: true, error: "", checkedAt: "2026-12-28T09:00:00Z" },
  inFlight: 2,
};

const failedBuild: ImageFactoryAdminBuild = {
  id: "b-1",
  configId: "c-1",
  hash: "s-0123456789abcdef",
  baseName: "bookworm",
  baseVersion: "0.20.1",
  status: "failed",
  startedAt: "2026-12-28T08:00:00Z",
  provider: "codebuild-ecr",
  logsUrl: "https://console.aws.amazon.com/cloudwatch/home#logEvent",
  failureClass: "build",
  failureReason: "E: Unable to locate package foo",
};

describe("ImageFactoryHealthPanel", () => {
  beforeEach(() => {
    mockGetHealth.mockReset();
    mockListBuilds.mockReset();
  });

  it("shows provider, probe, in-flight count and recent builds with class + logs link", async () => {
    mockGetHealth.mockResolvedValue(okHealth);
    mockListBuilds.mockResolvedValue([failedBuild]);
    render(<ImageFactoryHealthPanel />);

    await waitFor(() => expect(screen.getByTestId("if-provider")).toHaveTextContent("codebuild-ecr"));
    expect(screen.getByTestId("if-probe")).toHaveTextContent("ok");
    expect(screen.getByTestId("if-inflight")).toHaveTextContent("2");
    expect(screen.getByText("build")).toBeInTheDocument();
    const link = screen.getByRole("link", { name: "logs" });
    expect(link).toHaveAttribute("href", failedBuild.logsUrl);
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(mockGetHealth).toHaveBeenCalledWith(false);
  });

  it("shows a failed probe and disabled builds", async () => {
    mockGetHealth.mockResolvedValue({
      provider: "",
      explicit: false,
      probe: { ok: false, error: "image builds are disabled" },
      inFlight: 0,
    });
    mockListBuilds.mockResolvedValue([]);
    render(<ImageFactoryHealthPanel />);

    await waitFor(() => expect(screen.getByTestId("if-provider")).toHaveTextContent("builds disabled"));
    expect(screen.getByTestId("if-probe")).toHaveTextContent("failed: image builds are disabled");
    expect(screen.getByText("No builds yet.")).toBeInTheDocument();
  });

  it("never renders a non-http logs link", async () => {
    mockGetHealth.mockResolvedValue(okHealth);
    mockListBuilds.mockResolvedValue([{ ...failedBuild, logsUrl: "javascript:alert(1)" }]);
    render(<ImageFactoryHealthPanel />);
    await waitFor(() => expect(screen.getByTestId("if-provider")).toBeInTheDocument());
    expect(screen.queryByRole("link", { name: "logs" })).not.toBeInTheDocument();
  });

  it("Re-check forces a fresh probe", async () => {
    mockGetHealth.mockResolvedValue(okHealth);
    mockListBuilds.mockResolvedValue([]);
    render(<ImageFactoryHealthPanel />);
    await waitFor(() => expect(screen.getByTestId("if-provider")).toBeInTheDocument());

    await userEvent.click(screen.getByRole("button", { name: "Re-check" }));
    await waitFor(() => expect(mockGetHealth).toHaveBeenLastCalledWith(true));
  });

  it("surfaces a load error", async () => {
    mockGetHealth.mockRejectedValue(new Error("boom"));
    mockListBuilds.mockResolvedValue([]);
    render(<ImageFactoryHealthPanel />);
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("boom"));
  });
});
