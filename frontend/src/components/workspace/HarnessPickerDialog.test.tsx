import { describe, expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { HarnessPickerDialog } from "./HarnessPickerDialog";
import { render } from "../../test/utils";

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

  // tsk-crimson-tanker-endures: a withheld harness renders its reason in
  // the picker (never a silent omission) and is not selectable.
  it("renders the reason for an enabled harness this deployment cannot deliver", () => {
    renderPicker({
      options: ["opencode"],
      unavailable: [{ id: "pi", reason: "pi requires the agentd sidecar topology" }],
    });
    const note = screen.getByTestId("harness-picker-unavailable");
    expect(note).toHaveTextContent(/pi is enabled on this instance but not\s+available here: pi requires the agentd sidecar topology/);
    expect(screen.queryByRole("radio", { name: /pi/i })).not.toBeInTheDocument();
  });

  it("renders no unavailable note when every enabled harness is offered", () => {
    renderPicker({});
    expect(screen.queryByTestId("harness-picker-unavailable")).not.toBeInTheDocument();
  });
});
