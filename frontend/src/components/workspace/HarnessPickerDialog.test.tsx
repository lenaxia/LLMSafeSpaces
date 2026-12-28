import { beforeEach, describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HarnessPickerDialog, unavailableHarnesses } from "./HarnessPickerDialog";
import { render } from "../../test/utils";
import type { HarnessCatalog } from "../../api/harnesses";

const mockList = vi.fn();
vi.mock("../../api/harnesses", () => ({
  harnessesApi: { list: () => mockList() },
}));

const PI_REASON =
  'workspace harness "pi" requires the agentd sidecar topology (set helm agentdSidecar.enabled on this controller)';

function catalog(piBuildable: boolean): HarnessCatalog {
  return {
    harnesses: [
      { id: "opencode", description: "", enabled: true, locked: true, buildable: true },
      piBuildable
        ? { id: "pi", description: "", enabled: true, locked: false, buildable: true }
        : // The real API shape (#2660 + withheld): an unbuildable harness is
          // never enabled; withheld says harness.enabled listed it.
          { id: "pi", description: "", enabled: false, locked: false, buildable: false, unbuildableReason: PI_REASON, withheld: true },
    ],
    enabled: piBuildable ? ["opencode", "pi"] : ["opencode"],
  };
}

beforeEach(() => {
  mockList.mockReset();
  mockList.mockResolvedValue(catalog(true));
});

function renderPicker(over: Partial<Parameters<typeof HarnessPickerDialog>[0]> = {}) {
  const onSubmit = vi.fn();
  const props: Parameters<typeof HarnessPickerDialog>[0] = {
    open: true,
    onOpenChange: vi.fn(),
    workspaceName: "My Workspace",
    options: ["opencode", "pi"],
    submitting: false,
    onSubmit,
    ...over,
  };
  const view = render(<HarnessPickerDialog {...props} />);
  return { props, onSubmit, ...view };
}

describe("HarnessPickerDialog — the first-session picker", () => {
  it("renders the enabled harnesses with name, blurb, and icon", () => {
    renderPicker();

    const dialog = screen.getByRole("dialog");
    expect(dialog).toBeInTheDocument();
    expect(screen.getByText("opencode")).toBeInTheDocument();
    expect(screen.getByText(/terminal-native coding agent/i)).toBeInTheDocument();
    expect(screen.getByText("pi")).toBeInTheDocument();
    expect(screen.getByText(/minimal, hackable agent runtime/i)).toBeInTheDocument();
  });

  it("preselects the platform default (opencode)", () => {
    renderPicker();

    expect(screen.getByRole("radio", { name: /opencode/i })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByRole("radio", { name: /pi/i })).toHaveAttribute("aria-checked", "false");
  });

  it("submits the selected harness — the required selection rides the submit", async () => {
    const user = userEvent.setup();
    const { onSubmit } = renderPicker();

    // Default preselect submits as-is…
    await user.click(screen.getByTestId("harness-picker-submit"));
    expect(onSubmit).toHaveBeenCalledWith("opencode");

    // …and an explicit change submits the choice.
    await user.click(screen.getByRole("radio", { name: /pi/i }));
    await user.click(screen.getByTestId("harness-picker-submit"));
    expect(onSubmit).toHaveBeenLastCalledWith("pi");
  });

  it("keyboard: arrows move the selection and the live region announces it (#2021)", async () => {
    const user = userEvent.setup();
    renderPicker();

    const opencode = screen.getByRole("radio", { name: /opencode/i });
    await user.click(opencode);
    await user.keyboard("{ArrowDown}");

    expect(screen.getByRole("radio", { name: /pi/i })).toHaveFocus();
    expect(screen.getByRole("radio", { name: /pi/i })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByTestId("harness-picker-announcement")).toHaveTextContent(
      "Selected harness: pi",
    );

    await user.keyboard("{ArrowUp}");
    expect(screen.getByRole("radio", { name: /opencode/i })).toHaveFocus();
    expect(screen.getByRole("radio", { name: /opencode/i })).toHaveAttribute("aria-checked", "true");
  });

  it("roving tabindex: only the selected radio is tabbable", () => {
    renderPicker();

    expect(screen.getByRole("radio", { name: /opencode/i })).toHaveAttribute("tabindex", "0");
    expect(screen.getByRole("radio", { name: /pi/i })).toHaveAttribute("tabindex", "-1");
  });

  it("renders the error and disables submit while submitting", () => {
    renderPicker({ submitting: true, error: "Failed to create session" });

    expect(screen.getByText("Failed to create session")).toBeInTheDocument();
    expect(screen.getByTestId("harness-picker-submit")).toBeDisabled();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeDisabled();
  });

  it("cancel dismisses without submitting — no session is created", async () => {
    const user = userEvent.setup();
    const { props, onSubmit } = renderPicker();

    await user.click(screen.getByRole("button", { name: "Cancel" }));

    expect(onSubmit).not.toHaveBeenCalled();
    expect(props.onOpenChange).toHaveBeenCalledWith(false);
  });

  // #2446 — the picker renders the workspace's phase pre-emptively (the
  // missing-indicator shape): the phase is visible where the choice
  // happens, BEFORE the submit, not only as a post-failure error. Born-red
  // on the pre-fix tree: the dialog had no phase surface at all.
  it("renders the workspace's phase pre-emptively while the workspace is not ready", () => {
    renderPicker({ phase: "Creating" });

    const phase = screen.getByTestId("harness-picker-phase");
    expect(phase).toHaveAttribute("data-phase", "Creating");
    expect(phase).toHaveTextContent("Creating");
    // The store-and-apply promise, stated at the choice: the bind lands
    // now and applies when the workspace is ready.
    expect(phase).toHaveTextContent(/binds now/i);
  });

  it("flips the indicator to the bind-wait vocabulary while the bind is in flight", () => {
    renderPicker({ phase: "Creating", submitting: true });

    const phase = screen.getByTestId("harness-picker-phase");
    expect(phase).toHaveTextContent(/waiting for the workspace/i);
    expect(phase).toHaveAttribute("data-phase", "Creating");
    expect(screen.getByTestId("harness-picker-submit")).toHaveTextContent("Creating…");
  });

  it("renders no phase indicator on a ready workspace or an absent phase", () => {
    const { unmount } = renderPicker({ phase: "Active" });
    expect(screen.queryByTestId("harness-picker-phase")).not.toBeInTheDocument();
    unmount();

    renderPicker({});
    expect(screen.queryByTestId("harness-picker-phase")).not.toBeInTheDocument();
  });

  it("names an enabled harness the controller cannot build, with the reason — never a silent omission", async () => {
    mockList.mockResolvedValue(catalog(false));
    renderPicker({ options: ["opencode"] });

    const note = await screen.findByTestId("harness-picker-unavailable-pi");
    expect(note).toHaveTextContent("agentdSidecar.enabled");
    // Not offered as a choice.
    expect(screen.queryByRole("radio", { name: /^pi/i })).not.toBeInTheDocument();
  });

  it("shows no unavailable note when every enabled harness is buildable", async () => {
    renderPicker();
    await screen.findByRole("radio", { name: /pi/i });
    expect(mockList).toHaveBeenCalled();
    expect(screen.queryByTestId("harness-picker-unavailable")).not.toBeInTheDocument();
  });

  it("still offers the server's list when the catalog read fails", async () => {
    mockList.mockRejectedValue(new Error("boom"));
    renderPicker();
    expect(screen.getByRole("radio", { name: /opencode/i })).toBeInTheDocument();
    expect(screen.queryByTestId("harness-picker-unavailable")).not.toBeInTheDocument();
  });
});

describe("unavailableHarnesses", () => {
  it("lists withheld (listed, unbuildable, not-offered) harnesses only", () => {
    expect(unavailableHarnesses(undefined, ["opencode"])).toEqual([]);
    expect(unavailableHarnesses(catalog(true), ["opencode", "pi"])).toEqual([]);
    expect(unavailableHarnesses(catalog(false), ["opencode"])).toEqual([{ id: "pi", reason: PI_REASON }]);
    // An older API without the buildable field: treated as buildable.
    const old = catalog(true);
    old.harnesses = old.harnesses.map(({ buildable: _b, ...h }) => h);
    expect(unavailableHarnesses(old, ["opencode"])).toEqual([]);
    // An unbuildable harness the setting does not list is the admin's business, not the picker's.
    const off = catalog(false);
    off.harnesses = off.harnesses.map((h) => (h.id === "pi" ? { ...h, withheld: false } : h));
    expect(unavailableHarnesses(off, ["opencode"])).toEqual([]);
  });
});
