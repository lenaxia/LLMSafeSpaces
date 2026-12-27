import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor, fireEvent, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "../providers/ToastProvider";
import { ApiClientError } from "../api/client";

// Mock must be self-contained (vitest hoists vi.mock before imports)
vi.mock("../api/settings", () => ({
  settingsApi: {
    getAdminSchema: vi.fn().mockResolvedValue({
      settings: [
        { key: "email.provider", tier: 2, type: "string", default: "", category: "Email", label: "Provider", description: "Email provider" },
        { key: "auth.registrationEnabled", tier: 2, type: "bool", default: true, category: "Auth", label: "Registration", description: "Allow signups" },
      ],
      schemaVersion: 5,
    }),
    getAdminSettings: vi.fn().mockResolvedValue({ settings: {}, schemaVersion: 5 }),
    setAdminSetting: vi.fn(),
    testEmailSend: vi.fn(),
    applyWorkspaceDefaults: vi.fn(),
  },
}));

vi.mock("../api/harnesses", () => ({
  harnessesApi: {
    list: vi.fn().mockResolvedValue({
      harnesses: [
        { id: "opencode", description: "default", enabled: true, locked: true },
        { id: "pi", description: "second", enabled: false, locked: false },
      ],
      enabled: ["opencode"],
    }),
  },
}));

import { settingsApi } from "../api/settings";
import { AdminSettingsPage } from "./AdminSettingsPage";

function renderPage() {
  return render(
    <ToastProvider>
      <AdminSettingsPage />
    </ToastProvider>,
  );
}

function fillAndSend(recipient: string) {
  const input = screen.getByPlaceholderText("recipient@example.com");
  fireEvent.change(input, { target: { value: recipient } });
  fireEvent.click(screen.getByText("Send Test Email"));
}

describe("AdminSettingsPage", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it("renders email test section when Email category exists in schema", async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Email Test")).toBeInTheDocument();
    });
    expect(screen.getByPlaceholderText("recipient@example.com")).toBeInTheDocument();
    expect(screen.getByText("Send Test Email")).toBeInTheDocument();
  });

  it("does not render email test section when no Email category", async () => {
    vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce({
      settings: [{ key: "auth.registrationEnabled", tier: 2, type: "bool", default: true, category: "Auth", label: "Registration", description: "" }],
      schemaVersion: 5,
    });
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Instance Settings")).toBeInTheDocument();
    });
    expect(screen.queryByText("Email Test")).not.toBeInTheDocument();
  });

  it("calls testEmailSend and shows success toast on ses success", async () => {
    vi.mocked(settingsApi.testEmailSend).mockResolvedValueOnce({ sent: true, provider: "ses" });
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Send Test Email")).toBeInTheDocument();
    });

    fillAndSend("ops@test.com");

    await waitFor(() => {
      expect(settingsApi.testEmailSend).toHaveBeenCalledWith("ops@test.com");
    });
    await waitFor(() => {
      expect(screen.getByText(/Test email sent to ops@test.com via ses/)).toBeInTheDocument();
    });
  });

  it("shows noop toast when provider is noop", async () => {
    vi.mocked(settingsApi.testEmailSend).mockResolvedValueOnce({ sent: false, provider: "noop" });
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Send Test Email")).toBeInTheDocument();
    });

    fillAndSend("ops@test.com");

    await waitFor(() => {
      expect(screen.getByText(/noop.*configure SES/i)).toBeInTheDocument();
    });
  });

  it("shows error toast from ApiClientError when testEmailSend fails", async () => {
    vi.mocked(settingsApi.testEmailSend).mockRejectedValueOnce(
      new ApiClientError(502, { error: "sender not verified in SES; verify the fromAddress domain" }),
    );
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Send Test Email")).toBeInTheDocument();
    });

    fillAndSend("ops@test.com");

    await waitFor(() => {
      expect(screen.getByText(/sender not verified in SES/)).toBeInTheDocument();
    });
  });

  it("shows error toast when recipient is empty", async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByText("Send Test Email")).toBeInTheDocument();
    });

    fireEvent.click(screen.getByText("Send Test Email"));

    await waitFor(() => {
      expect(screen.getByText(/Enter a recipient email address/i)).toBeInTheDocument();
    });
    expect(settingsApi.testEmailSend).not.toHaveBeenCalled();
  });

  it("shows 'Admin access required' when the backend returns 404", async () => {
    vi.mocked(settingsApi.getAdminSchema).mockRejectedValueOnce(
      new ApiClientError(404, { error: "Not Found" }),
    );
    vi.mocked(settingsApi.getAdminSettings).mockRejectedValueOnce(
      new ApiClientError(404, { error: "Not Found" }),
    );

    renderPage();

    await waitFor(() => {
      expect(screen.getByText(/Admin access required/i)).toBeInTheDocument();
    });
  });

  it("shows an error toast when setAdminSetting throws", async () => {
    vi.mocked(settingsApi.setAdminSetting).mockRejectedValueOnce(new Error("Network error"));
    const user = userEvent.setup();

    renderPage();

    const toggle = await screen.findByRole("switch", { name: /registration/i });
    await user.click(toggle);

    await waitFor(() => {
      expect(screen.getByText("Network error")).toBeInTheDocument();
    });
  });
});

describe("AdminSettingsPage — Harnesses control (tsk-torrid-sapling-kicks)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  const harnessDef = {
    key: "harness.enabled", tier: 2, type: "strings" as const, default: ["opencode"],
    enum: ["opencode", "pi"], locked: ["opencode"], category: "Harness", label: "Enabled Harnesses", description: "",
  };

  it("renders the dedicated Harnesses control instead of the generic tag list", async () => {
    vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce({ settings: [harnessDef], schemaVersion: 18 });
    vi.mocked(settingsApi.getAdminSettings).mockResolvedValueOnce({ settings: { "harness.enabled": ["opencode"] }, schemaVersion: 18 });
    renderPage();
    await waitFor(() => expect(screen.getByText("Harnesses")).toBeInTheDocument());
    expect(screen.queryByText("Enabled Harnesses")).not.toBeInTheDocument();
    expect(screen.getByTestId("harness-row-pi")).toBeInTheDocument();
  });

  it("saves through the admin settings PUT and adopts the stored value", async () => {
    vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce({ settings: [harnessDef], schemaVersion: 18 });
    vi.mocked(settingsApi.getAdminSettings).mockResolvedValueOnce({ settings: { "harness.enabled": ["opencode"] }, schemaVersion: 18 });
    vi.mocked(settingsApi.setAdminSetting).mockResolvedValueOnce({ key: "harness.enabled", value: ["opencode", "pi"] });
    renderPage();
    const piRow = await screen.findByTestId("harness-row-pi");
    await userEvent.click(within(piRow).getByRole("switch"));
    await userEvent.click(screen.getByRole("button", { name: "Save harnesses" }));
    await waitFor(() =>
      expect(settingsApi.setAdminSetting).toHaveBeenCalledWith("harness.enabled", ["opencode", "pi"]),
    );
    // Stored value adopted: nothing left to save.
    await waitFor(() => expect(screen.getByRole("button", { name: "Save harnesses" })).toBeDisabled());
  });

  describe("Apply defaults to existing workspaces (settings audit S2)", () => {
    const autoSuspendSchema = {
      settings: [
        { key: "workspace.autoSuspend.enabled", tier: 2, type: "bool" as const, default: true, category: "Auto-Suspend", label: "Auto-Suspend", description: "Default for new workspaces; use Apply defaults for existing ones." },
      ],
      schemaVersion: 22,
    };
    const okResult = {
      updated: 3, unchanged: 1, skipped: 0, failed: [], resourcesKept: 0,
      applied: { autoSuspendEnabled: false, idleTimeoutSeconds: 7200, ttlSecondsAfterSuspended: 0, cpu: "500m", cpuLimit: "4.0", memory: "2Gi", memoryLimit: "16Gi" },
    };

    it("renders the action only when the Auto-Suspend category exists", async () => {
      renderPage();
      await waitFor(() => expect(screen.getByText("Instance Settings")).toBeInTheDocument());
      expect(screen.queryByRole("button", { name: "Apply defaults" })).not.toBeInTheDocument();
    });

    it("confirms, then calls the API and reports the counts", async () => {
      vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce(autoSuspendSchema);
      vi.mocked(settingsApi.applyWorkspaceDefaults).mockResolvedValueOnce(okResult);
      renderPage();
      const btn = await screen.findByRole("button", { name: "Apply defaults" });
      await userEvent.click(btn);
      // Nothing is applied before the confirmation.
      expect(settingsApi.applyWorkspaceDefaults).not.toHaveBeenCalled();
      const dialog = await screen.findByRole("dialog");
      await userEvent.click(within(dialog).getByRole("button", { name: "Apply defaults" }));
      await waitFor(() => expect(settingsApi.applyWorkspaceDefaults).toHaveBeenCalledTimes(1));
      expect(await screen.findByText(/Defaults applied: 3 updated, 1 already current/)).toBeInTheDocument();
    });

    it("reports workspaces whose custom size was kept", async () => {
      vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce(autoSuspendSchema);
      vi.mocked(settingsApi.applyWorkspaceDefaults).mockResolvedValueOnce({ ...okResult, resourcesKept: 2 });
      renderPage();
      await userEvent.click(await screen.findByRole("button", { name: "Apply defaults" }));
      await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply defaults" }));
      expect(await screen.findByText(/2 kept their custom CPU\/memory/)).toBeInTheDocument();
    });

    it("cancelling the confirmation applies nothing", async () => {
      vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce(autoSuspendSchema);
      renderPage();
      await userEvent.click(await screen.findByRole("button", { name: "Apply defaults" }));
      const dialog = await screen.findByRole("dialog");
      await userEvent.click(within(dialog).getByRole("button", { name: /cancel/i }));
      expect(settingsApi.applyWorkspaceDefaults).not.toHaveBeenCalled();
    });

    it("surfaces per-workspace failures as an error toast naming them", async () => {
      vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce(autoSuspendSchema);
      vi.mocked(settingsApi.applyWorkspaceDefaults).mockResolvedValueOnce({
        ...okResult, updated: 1, failed: [{ workspaceId: "ws-bad", error: "denied" }],
      });
      renderPage();
      await userEvent.click(await screen.findByRole("button", { name: "Apply defaults" }));
      await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply defaults" }));
      expect(await screen.findByText(/1 failed \(ws-bad\)/)).toBeInTheDocument();
    });

    it("surfaces an API error", async () => {
      vi.mocked(settingsApi.getAdminSchema).mockResolvedValueOnce(autoSuspendSchema);
      vi.mocked(settingsApi.applyWorkspaceDefaults).mockRejectedValueOnce(
        new ApiClientError(500, { error: "settings_read_failed" }),
      );
      renderPage();
      await userEvent.click(await screen.findByRole("button", { name: "Apply defaults" }));
      await userEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Apply defaults" }));
      expect(await screen.findByText("settings_read_failed")).toBeInTheDocument();
    });
  });
});
