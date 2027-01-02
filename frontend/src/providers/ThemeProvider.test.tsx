import { describe, expect, it, beforeEach, vi } from "vitest";
import { screen, act, waitFor } from "@testing-library/react";
import { render } from "@testing-library/react";
import { ThemeProvider, useTheme } from "./ThemeProvider";
import { _resetStoreFromStorage } from "../hooks/useUserSettings";

const mockSetUserSetting = vi.fn();
vi.mock("../api/settings", () => ({
  settingsApi: {
    setUserSetting: (k: string, v: unknown) => mockSetUserSetting(k, v),
    getUserSettings: vi.fn(),
    getUserSchema: vi.fn(),
  },
}));

function TestConsumer() {
  const { theme, resolved, setTheme } = useTheme();
  return (
    <div>
      <span data-testid="theme">{theme}</span>
      <span data-testid="resolved">{resolved}</span>
      <button onClick={() => setTheme("dark")}>dark</button>
      <button onClick={() => setTheme("light")}>light</button>
      <button onClick={() => setTheme("system")}>system</button>
    </div>
  );
}

describe("ThemeProvider", () => {
  beforeEach(() => {
    localStorage.clear();
    _resetStoreFromStorage();
    mockSetUserSetting.mockReset();
    mockSetUserSetting.mockResolvedValue({});
    document.documentElement.classList.remove("dark");
    document.documentElement.removeAttribute("data-compact");
  });

  it("defaults to system theme", () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    expect(screen.getByTestId("theme").textContent).toBe("system");
  });

  it("resolves system theme to light when matchMedia returns false", () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    expect(screen.getByTestId("resolved").textContent).toBe("light");
  });

  it("switches to dark theme", () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    act(() => { screen.getByText("dark").click(); });
    expect(screen.getByTestId("theme").textContent).toBe("dark");
    expect(screen.getByTestId("resolved").textContent).toBe("dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
  });

  it("switches to light theme", () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    act(() => { screen.getByText("dark").click(); });
    act(() => { screen.getByText("light").click(); });
    expect(screen.getByTestId("resolved").textContent).toBe("light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
  });

  it("persists theme to localStorage", () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    act(() => { screen.getByText("dark").click(); });
    expect(localStorage.getItem("lsp-theme")).toBe("dark");
  });

  it("reads theme from localStorage on mount", () => {
    localStorage.setItem("lsp-theme", "dark");
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    expect(screen.getByTestId("theme").textContent).toBe("dark");
    expect(screen.getByTestId("resolved").textContent).toBe("dark");
  });

  it("throws when useTheme is used outside provider", () => {
    expect(() => render(<TestConsumer />)).toThrow("useTheme must be used within ThemeProvider");
  });

  it("setTheme persists through exactly one PUT", async () => {
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    act(() => { screen.getByText("dark").click(); });
    await waitFor(() => expect(mockSetUserSetting).toHaveBeenCalledTimes(1));
    expect(mockSetUserSetting).toHaveBeenCalledWith("theme", "dark");
  });

  it("applies compactMode and fontSize from the shared settings store", async () => {
    const { _updateSettingsCache } = await import("../hooks/useUserSettings");
    render(<ThemeProvider><TestConsumer /></ThemeProvider>);
    act(() => { _updateSettingsCache({ compactMode: true, fontSize: 16 }); });
    expect(document.documentElement.getAttribute("data-compact")).toBe("true");
    expect(document.documentElement.style.fontSize).toBe("16px");
    act(() => { _updateSettingsCache({ compactMode: false }); });
    expect(document.documentElement.getAttribute("data-compact")).toBe("false");
    document.documentElement.style.fontSize = "";
  });
});
