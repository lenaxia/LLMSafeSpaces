// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, it, expect, vi, beforeEach } from "vitest";
import type { SettingDef } from "../../api/settings";
import type { HarnessCatalog } from "../../api/harnesses";
import { HarnessesControl } from "./HarnessesControl";

const mockList = vi.fn();
vi.mock("../../api/harnesses", () => ({
  harnessesApi: { list: () => mockList() },
}));

const def: SettingDef = {
  key: "harness.enabled",
  tier: 2,
  type: "strings",
  default: ["opencode"],
  enum: ["opencode", "pi"],
  locked: ["opencode"],
  category: "Harness",
  label: "Enabled Harnesses",
  description: "",
};

function catalog(enabled: string[], extra: Partial<HarnessCatalog> = {}): HarnessCatalog {
  return {
    harnesses: [
      { id: "opencode", description: "opencode serve, HTTP+SSE (the default harness)", enabled: true, locked: true },
      { id: "pi", description: "earendil-works/pi, RPC mode (the second harness)", enabled: enabled.includes("pi"), locked: false },
    ],
    enabled,
    ...extra,
  };
}

function switchFor(id: string) {
  return within(screen.getByTestId(`harness-row-${id}`)).getByRole("switch");
}

beforeEach(() => {
  vi.clearAllMocks();
  mockList.mockResolvedValue(catalog(["opencode"]));
});

describe("HarnessesControl", () => {
  it("lists every registry harness with its description", async () => {
    render(<HarnessesControl def={def} value={["opencode"]} onSave={vi.fn()} />);
    expect(screen.getByText("Harnesses")).toBeInTheDocument();
    expect(screen.getByTestId("harness-row-opencode")).toBeInTheDocument();
    expect(screen.getByTestId("harness-row-pi")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByText(/earendil-works\/pi/)).toBeInTheDocument());
    expect(screen.getByText(/Currently offered for new workspaces: opencode/)).toBeInTheDocument();
  });

  it("explains that existing workspaces keep their bound harness", async () => {
    render(<HarnessesControl def={def} value={["opencode"]} onSave={vi.fn()} />);
    await screen.findByText(/earendil-works\/pi/);
    expect(screen.getByText(/Existing workspaces keep the\s+harness they are already bound to/)).toBeInTheDocument();
  });

  it("shows opencode locked on: checked, disabled, badged", async () => {
    render(<HarnessesControl def={def} value={[]} onSave={vi.fn()} />);
    await screen.findByText(/earendil-works\/pi/);
    const oc = switchFor("opencode");
    expect(oc).toHaveAttribute("aria-checked", "true");
    expect(oc).toBeDisabled();
    expect(within(screen.getByTestId("harness-row-opencode")).getByText("Always on")).toBeInTheDocument();
    expect(switchFor("pi")).not.toBeDisabled();
    expect(within(screen.getByTestId("harness-row-pi")).queryByText("Always on")).not.toBeInTheDocument();
  });

  it("toggles pi and saves the FULL list through onSave, then shows the effective list", async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    render(<HarnessesControl def={def} value={["opencode"]} onSave={onSave} />);
    const save = screen.getByRole("button", { name: "Save harnesses" });
    expect(save).toBeDisabled(); // nothing changed yet

    await userEvent.click(switchFor("pi"));
    expect(switchFor("pi")).toHaveAttribute("aria-checked", "true");
    expect(save).not.toBeDisabled();

    mockList.mockResolvedValue(catalog(["opencode", "pi"]));
    await userEvent.click(save);

    expect(onSave).toHaveBeenCalledWith("harness.enabled", ["opencode", "pi"]);
    await waitFor(() =>
      expect(screen.getByRole("status")).toHaveTextContent("Saved. Offered for new workspaces: opencode, pi"),
    );
  });

  it("toggling pi off saves opencode only (opencode is never dropped)", async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    mockList.mockResolvedValue(catalog(["opencode", "pi"]));
    render(<HarnessesControl def={def} value={["opencode", "pi"]} onSave={onSave} />);
    await userEvent.click(switchFor("pi"));
    // Clicking the locked switch is inert.
    await userEvent.click(switchFor("opencode"));
    mockList.mockResolvedValue(catalog(["opencode"]));
    await userEvent.click(screen.getByRole("button", { name: "Save harnesses" }));
    expect(onSave).toHaveBeenCalledWith("harness.enabled", ["opencode"]);
    await waitFor(() =>
      expect(screen.getByRole("status")).toHaveTextContent("Offered for new workspaces: opencode"),
    );
  });

  it("surfaces a save error inline and keeps the draft", async () => {
    const onSave = vi.fn().mockRejectedValue(
      new Error('key "harness.enabled": unknown value(s) "pii"; valid values: opencode, pi'),
    );
    render(<HarnessesControl def={def} value={["opencode"]} onSave={onSave} />);
    await userEvent.click(switchFor("pi"));
    await userEvent.click(screen.getByRole("button", { name: "Save harnesses" }));
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("valid values: opencode, pi"));
    expect(switchFor("pi")).toHaveAttribute("aria-checked", "true");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("warns when the catalog is the read-failure fallback", async () => {
    mockList.mockResolvedValue(
      catalog(["opencode"], { fallback: true, fallbackReason: "failed to load instance settings: db down" }),
    );
    render(<HarnessesControl def={def} value={["opencode", "pi"]} onSave={vi.fn()} />);
    await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(/offering opencode only/));
    expect(screen.getByRole("alert")).toHaveTextContent("db down");
  });

  it("still renders the registry list when the catalog read fails", async () => {
    mockList.mockRejectedValue(new Error("boom"));
    render(<HarnessesControl def={def} value={["opencode"]} onSave={vi.fn()} />);
    await waitFor(() => expect(screen.getByText(/Live harness status unavailable: boom/)).toBeInTheDocument());
    expect(screen.getByTestId("harness-row-pi")).toBeInTheDocument();
  });

  it("shows a harness the controller cannot build as disabled, with the reason", async () => {
    const reason =
      'workspace harness "pi" requires the agentd sidecar topology (supervise-pi is a PID-1 supervisor; set helm agentdSidecar.enabled on this controller)';
    const c = catalog(["opencode"]);
    c.harnesses = c.harnesses.map((h) => (h.id === "pi" ? { ...h, buildable: false, unbuildableReason: reason } : h));
    mockList.mockResolvedValue(c);
    render(<HarnessesControl def={def} value={["opencode"]} onSave={vi.fn()} />);
    await waitFor(() => expect(screen.getByTestId("harness-unbuildable-pi")).toHaveTextContent("agentdSidecar.enabled"));
    expect(switchFor("pi")).toBeDisabled();
    expect(switchFor("pi")).toHaveAttribute("aria-checked", "false");
    expect(screen.queryByTestId("harness-unbuildable-opencode")).not.toBeInTheDocument();
  });

  it("lets an already-enabled unbuildable harness be turned off", async () => {
    const onSave = vi.fn().mockResolvedValue(undefined);
    const c = catalog(["opencode"]);
    c.harnesses = c.harnesses.map((h) =>
      h.id === "pi" ? { ...h, buildable: false, unbuildableReason: "needs the sidecar" } : h,
    );
    mockList.mockResolvedValue(c);
    render(<HarnessesControl def={def} value={["opencode", "pi"]} onSave={onSave} />);
    await screen.findByTestId("harness-unbuildable-pi");
    expect(switchFor("pi")).not.toBeDisabled();
    await userEvent.click(switchFor("pi"));
    expect(switchFor("pi")).toBeDisabled(); // off now, and it cannot be turned back on
    await userEvent.click(screen.getByRole("button", { name: "Save harnesses" }));
    expect(onSave).toHaveBeenCalledWith("harness.enabled", ["opencode"]);
  });

  it("is read-only when Helm manages the setting", async () => {
    render(<HarnessesControl def={{ ...def, readOnly: true }} value={["opencode"]} onSave={vi.fn()} />);
    await screen.findByText(/earendil-works\/pi/);
    expect(switchFor("pi")).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save harnesses" })).toBeDisabled();
    expect(screen.getByText(/Managed by Helm/)).toBeInTheDocument();
  });
});
