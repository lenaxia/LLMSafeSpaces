import { describe, expect, it, beforeEach, vi } from "vitest";
import { render, screen, waitFor, act } from "@testing-library/react";
import { ThemeProvider } from "../../providers/ThemeProvider";
import { UserSettingsTab } from "./UserSettingsTab";
import { _resetStoreFromStorage } from "../../hooks/useUserSettings";

const mockSetUserSetting = vi.fn();
vi.mock("../../api/settings", () => ({
  settingsApi: {
    getUserSettings: () => Promise.resolve({ settings: { theme: "system", fontSize: 14, compactMode: false }, schemaVersion: 18 }),
    getUserSchema: () => Promise.resolve({ settings: [], schemaVersion: 18 }),
    setUserSetting: (k: string, v: unknown) => mockSetUserSetting(k, v),
  },
}));

const mockToast = vi.fn();
vi.mock("../../providers/ToastProvider", () => ({ useToast: () => ({ toast: mockToast }) }));

// SettingsForm's Radix controls are exercised in SettingsForm.test.tsx; here
// the seam under test is UserSettingsTab.onSave → PUT count + side effects.
vi.mock("./SettingsForm", () => ({
  SettingsForm: ({ onSave }: { onSave: (k: string, v: unknown) => Promise<void> }) => (
    <div>
      <button onClick={() => void onSave("theme", "dark").catch(() => {})}>theme-dark</button>
      <button onClick={() => void onSave("fontSize", 20).catch(() => {})}>font-20</button>
      <button onClick={() => void onSave("compactMode", true).catch(() => {})}>compact-on</button>
    </div>
  ),
}));

function renderTab() {
  return render(
    <ThemeProvider>
      <UserSettingsTab />
    </ThemeProvider>,
  );
}

describe("UserSettingsTab save", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    _resetStoreFromStorage();
    document.documentElement.classList.remove("dark");
    document.documentElement.style.fontSize = "";
    document.documentElement.removeAttribute("data-compact");
    mockSetUserSetting.mockResolvedValue({});
  });

  it("saving the theme issues exactly one PUT and applies it", async () => {
    renderTab();
    const btn = await screen.findByText("theme-dark");
    await act(async () => { btn.click(); });

    await waitFor(() => expect(document.documentElement.classList.contains("dark")).toBe(true));
    expect(mockSetUserSetting).toHaveBeenCalledTimes(1);
    expect(mockSetUserSetting).toHaveBeenCalledWith("theme", "dark");
    expect(localStorage.getItem("lsp-theme")).toBe("dark");
  });

  it("saving fontSize and compactMode issues one PUT each and applies them", async () => {
    renderTab();
    const font = await screen.findByText("font-20");
    await act(async () => { font.click(); });
    await act(async () => { screen.getByText("compact-on").click(); });

    expect(mockSetUserSetting).toHaveBeenCalledTimes(2);
    await waitFor(() => expect(document.documentElement.style.fontSize).toBe("20px"));
    expect(document.documentElement.getAttribute("data-compact")).toBe("true");
  });

  it("a rejected save is toasted and rolled back", async () => {
    mockSetUserSetting.mockRejectedValueOnce(new Error("nope"));
    renderTab();
    const btn = await screen.findByText("theme-dark");
    await act(async () => { btn.click(); });

    await waitFor(() => expect(mockToast).toHaveBeenCalledWith("nope", "error"));
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(mockSetUserSetting).toHaveBeenCalledTimes(1);
  });
});
