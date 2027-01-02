import { describe, expect, it, beforeEach, vi } from "vitest";
import { render, waitFor } from "@testing-library/react";
import { ThemeProvider } from "./ThemeProvider";
import { UserSettingsSync } from "./UserSettingsSync";
import { _resetStoreFromStorage } from "../hooks/useUserSettings";

// F19: the old sync was gated on document.cookie containing lsp_session,
// but the session cookie is HttpOnly, so the gate never opened in a real
// browser. These tests keep document.cookie EMPTY (what a browser exposes)
// and drive the sync from the authenticated user instead.

const mockGetUserSettings = vi.fn();
const mockSetUserSetting = vi.fn();
vi.mock("../api/settings", () => ({
  settingsApi: {
    getUserSettings: () => mockGetUserSettings(),
    setUserSetting: (k: string, v: unknown) => mockSetUserSetting(k, v),
    getUserSchema: vi.fn(),
  },
}));

let mockUser: { id: string } | null = null;
vi.mock("./AuthProvider", () => ({
  useAuth: () => ({ user: mockUser }),
}));

function renderApp() {
  return render(
    <ThemeProvider>
      <UserSettingsSync />
    </ThemeProvider>,
  );
}

describe("UserSettingsSync + ThemeProvider (fresh browser profile)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    _resetStoreFromStorage();
    mockUser = null;
    const html = document.documentElement;
    html.classList.remove("dark");
    html.style.fontSize = "";
    html.removeAttribute("data-compact");
    expect(document.cookie).not.toContain("lsp_session");
  });

  it("applies the stored server theme, fontSize and compactMode at app load", async () => {
    mockUser = { id: "u1" };
    mockGetUserSettings.mockResolvedValue({
      settings: { theme: "dark", fontSize: 18, compactMode: true },
      schemaVersion: 18,
    });

    renderApp();

    const html = document.documentElement;
    await waitFor(() => expect(html.classList.contains("dark")).toBe(true));
    expect(html.style.fontSize).toBe("18px");
    expect(html.getAttribute("data-compact")).toBe("true");
    expect(localStorage.getItem("lsp-theme")).toBe("dark");
    expect(mockSetUserSetting).not.toHaveBeenCalled();
  });

  it("does not fetch before the user is authenticated", () => {
    mockUser = null;
    renderApp();
    expect(mockGetUserSettings).not.toHaveBeenCalled();
  });

  it("ignores an out-of-range fontSize from the server", async () => {
    mockUser = { id: "u1" };
    mockGetUserSettings.mockResolvedValue({ settings: { fontSize: 99, compactMode: false }, schemaVersion: 18 });
    renderApp();
    await waitFor(() => expect(document.documentElement.getAttribute("data-compact")).toBe("false"));
    expect(document.documentElement.style.fontSize).toBe("");
  });

  it("keeps the local theme when the settings fetch fails", async () => {
    localStorage.setItem("lsp-theme", "dark");
    mockUser = { id: "u1" };
    mockGetUserSettings.mockRejectedValue(new Error("offline"));
    renderApp();
    await waitFor(() => expect(mockGetUserSettings).toHaveBeenCalledTimes(1));
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("re-applies cached appearance from localStorage before the fetch resolves", () => {
    localStorage.setItem(
      "llmsafespaces_user_settings",
      JSON.stringify({ theme: "dark", fontSize: 20, compactMode: true }),
    );
    _resetStoreFromStorage();
    mockUser = { id: "u1" };
    mockGetUserSettings.mockReturnValue(new Promise(() => {}));
    renderApp();
    const html = document.documentElement;
    expect(html.classList.contains("dark")).toBe(true);
    expect(html.style.fontSize).toBe("20px");
    expect(html.getAttribute("data-compact")).toBe("true");
  });
});
