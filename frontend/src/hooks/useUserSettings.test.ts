import { renderHook, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { useUserSettings, _resetStoreFromStorage } from "./useUserSettings";

const mockGetUserSettings = vi.fn();
const mockSetUserSetting = vi.fn();

vi.mock("../api/settings", () => ({
  settingsApi: {
    getUserSettings: () => mockGetUserSettings(),
    setUserSetting: (key: string, value: unknown) => mockSetUserSetting(key, value),
    getUserSchema: vi.fn(),
  },
}));

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  _resetStoreFromStorage();
});

describe("useUserSettings", () => {
  it("returns empty settings initially when no cache", () => {
    mockGetUserSettings.mockReturnValue(new Promise(() => {}));
    const { result } = renderHook(() => useUserSettings());
    expect(result.current.settings).toEqual({});
    expect(result.current.loading).toBe(true);
  });

  it("loads settings from API on mount", async () => {
    mockGetUserSettings.mockResolvedValue({ settings: { theme: "dark", fontSize: 16 }, schemaVersion: 1 });
    const { result } = renderHook(() => useUserSettings());

    await waitFor(() => {
      expect(result.current.loading).toBe(false);
    });
    expect(result.current.settings.theme).toBe("dark");
    expect(result.current.settings.fontSize).toBe(16);
  });

  it("caches settings in localStorage", async () => {
    mockGetUserSettings.mockResolvedValue({ settings: { theme: "dark" }, schemaVersion: 1 });
    renderHook(() => useUserSettings());

    await waitFor(() => {
      const cached = JSON.parse(localStorage.getItem("llmsafespaces_user_settings")!);
      expect(cached.theme).toBe("dark");
    });
  });

  it("reads from localStorage cache on mount", () => {
    localStorage.setItem("llmsafespaces_user_settings", JSON.stringify({ theme: "light" }));
    _resetStoreFromStorage();
    mockGetUserSettings.mockReturnValue(new Promise(() => {}));

    const { result } = renderHook(() => useUserSettings());
    expect(result.current.settings.theme).toBe("light");
  });

  it("API overrides localStorage cache", async () => {
    localStorage.setItem("llmsafespaces_user_settings", JSON.stringify({ theme: "light" }));
    _resetStoreFromStorage();
    mockGetUserSettings.mockResolvedValue({ settings: { theme: "dark" }, schemaVersion: 1 });

    const { result } = renderHook(() => useUserSettings());
    await waitFor(() => {
      expect(result.current.settings.theme).toBe("dark");
    });
  });

  it("setSetting updates optimistically and calls API", async () => {
    mockGetUserSettings.mockResolvedValue({ settings: { theme: "light" }, schemaVersion: 1 });
    mockSetUserSetting.mockResolvedValue({});

    const { result } = renderHook(() => useUserSettings());
    await waitFor(() => expect(result.current.loading).toBe(false));

    await result.current.setSetting("theme", "dark");

    await waitFor(() => {
      expect(result.current.settings.theme).toBe("dark");
    });
    expect(mockSetUserSetting).toHaveBeenCalledWith("theme", "dark");
  });

  it("falls back to cache when API fails", async () => {
    localStorage.setItem("llmsafespaces_user_settings", JSON.stringify({ theme: "cached" }));
    _resetStoreFromStorage();
    mockGetUserSettings.mockRejectedValue(new Error("network"));

    const { result } = renderHook(() => useUserSettings());
    await waitFor(() => expect(result.current.loading).toBe(false));

    expect(result.current.settings.theme).toBe("cached");
  });

  it("rolls back the optimistic value when the PUT is rejected", async () => {
    mockGetUserSettings.mockResolvedValue({ settings: { notifyAskWebhookURL: "https://ok.example" }, schemaVersion: 18 });
    mockSetUserSetting.mockRejectedValue(new Error("invalid"));

    const { result } = renderHook(() => useUserSettings());
    await waitFor(() => expect(result.current.loading).toBe(false));

    await expect(result.current.setSetting("notifyAskWebhookURL", "http://bad")).rejects.toThrow("invalid");
    await waitFor(() => {
      expect(result.current.settings.notifyAskWebhookURL).toBe("https://ok.example");
    });
    const cached = JSON.parse(localStorage.getItem("llmsafespaces_user_settings")!);
    expect(cached.notifyAskWebhookURL).toBe("https://ok.example");
  });

  it("rollback restores an absent key as absent", async () => {
    mockGetUserSettings.mockResolvedValue({ settings: {}, schemaVersion: 18 });
    mockSetUserSetting.mockRejectedValue(new Error("invalid"));
    const { result } = renderHook(() => useUserSettings());
    await waitFor(() => expect(result.current.loading).toBe(false));

    await expect(result.current.setSetting("fontSize", 99)).rejects.toThrow();
    await waitFor(() => expect("fontSize" in result.current.settings).toBe(false));
  });

  // Racing same-key writes (e.g. clicking theme "Dark" then "System" before
  // either PUT settles). The store must end on a value the server accepted.
  function deferred() {
    let resolve!: () => void;
    let reject!: (e: Error) => void;
    const promise = new Promise<void>((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  }

  async function mountWithTheme(theme: string) {
    mockGetUserSettings.mockResolvedValue({ settings: { theme }, schemaVersion: 19 });
    const hook = renderHook(() => useUserSettings());
    await waitFor(() => expect(hook.result.current.loading).toBe(false));
    return hook;
  }

  it("two racing same-key writes whose PUTs both reject leave the server-confirmed value", async () => {
    const { result } = await mountWithTheme("light");
    const a = deferred();
    const b = deferred();
    mockSetUserSetting.mockReturnValueOnce(a.promise).mockReturnValueOnce(b.promise);

    const pa = result.current.setSetting("theme", "dark");
    const pb = result.current.setSetting("theme", "system");
    a.reject(new Error("down"));
    await expect(pa).rejects.toThrow("down");
    b.reject(new Error("down"));
    await expect(pb).rejects.toThrow("down");

    await waitFor(() => expect(result.current.settings.theme).toBe("light"));
    expect(JSON.parse(localStorage.getItem("llmsafespaces_user_settings")!).theme).toBe("light");
  });

  it("a rejected later write falls back to an earlier write the server accepted", async () => {
    const { result } = await mountWithTheme("light");
    const a = deferred();
    const b = deferred();
    mockSetUserSetting.mockReturnValueOnce(a.promise).mockReturnValueOnce(b.promise);

    const pa = result.current.setSetting("theme", "dark");
    const pb = result.current.setSetting("theme", "system");
    b.reject(new Error("down"));
    await expect(pb).rejects.toThrow("down");
    // A is still in flight: nothing is rolled back yet.
    expect(result.current.settings.theme).toBe("system");
    a.resolve();
    await pa;

    await waitFor(() => expect(result.current.settings.theme).toBe("dark"));
  });

  it("an accepted later write wins over a rejected earlier one", async () => {
    const { result } = await mountWithTheme("light");
    const a = deferred();
    const b = deferred();
    mockSetUserSetting.mockReturnValueOnce(a.promise).mockReturnValueOnce(b.promise);

    const pa = result.current.setSetting("theme", "dark");
    const pb = result.current.setSetting("theme", "system");
    b.resolve();
    await pb;
    a.reject(new Error("down"));
    await expect(pa).rejects.toThrow("down");

    await waitFor(() => expect(result.current.settings.theme).toBe("system"));
  });
});
