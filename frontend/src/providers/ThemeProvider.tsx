import { createContext, useCallback, useContext, useEffect, useState } from "react";
import type { ReactNode } from "react";
import { setUserSetting, useUserSetting } from "../hooks/useUserSettings";

type Theme = "light" | "dark" | "system";

interface ThemeContextValue {
  theme: Theme;
  resolved: "light" | "dark";
  setTheme: (t: Theme) => void;
}

const ThemeContext = createContext<ThemeContextValue | null>(null);

const THEME_KEY = "lsp-theme";
const FONT_SIZE_MIN = 10;
const FONT_SIZE_MAX = 24;

function getSystemTheme(): "light" | "dark" {
  return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

function isTheme(v: unknown): v is Theme {
  return v === "light" || v === "dark" || v === "system";
}

/** Applies the appearance preferences held in the shared user-settings store
 * (theme, fontSize, compactMode) to the document. The store is filled from
 * localStorage at boot and from the server by UserSettingsSync once the user
 * is authenticated, so a stored preference applies at app load on any
 * device — not only after /settings is visited. */
export function ThemeProvider({ children }: { children: ReactNode }) {
  const storedTheme = useUserSetting<unknown>("theme", undefined);
  const fontSize = useUserSetting<unknown>("fontSize", undefined);
  const compactMode = useUserSetting<unknown>("compactMode", undefined);

  const [localTheme] = useState<Theme>(() => {
    const v = localStorage.getItem(THEME_KEY);
    return isTheme(v) ? v : "system";
  });
  const theme: Theme = isTheme(storedTheme) ? storedTheme : localTheme;
  const [resolved, setResolved] = useState<"light" | "dark">(
    theme === "system" ? getSystemTheme() : theme,
  );

  const setTheme = useCallback((t: Theme) => {
    setUserSetting("theme", t).catch(() => {});
  }, []);

  useEffect(() => {
    localStorage.setItem(THEME_KEY, theme);
    const r = theme === "system" ? getSystemTheme() : theme;
    setResolved(r);
    document.documentElement.classList.toggle("dark", r === "dark");
  }, [theme]);

  useEffect(() => {
    if (theme !== "system") return;
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    const handler = () => {
      const r = getSystemTheme();
      setResolved(r);
      document.documentElement.classList.toggle("dark", r === "dark");
    };
    mq.addEventListener("change", handler);
    return () => mq.removeEventListener("change", handler);
  }, [theme]);

  useEffect(() => {
    if (typeof fontSize === "number" && fontSize >= FONT_SIZE_MIN && fontSize <= FONT_SIZE_MAX) {
      document.documentElement.style.fontSize = `${fontSize}px`;
    }
  }, [fontSize]);

  useEffect(() => {
    if (compactMode === undefined) return;
    document.documentElement.setAttribute("data-compact", String(!!compactMode));
  }, [compactMode]);

  return (
    <ThemeContext.Provider value={{ theme, resolved, setTheme }}>
      {children}
    </ThemeContext.Provider>
  );
}

export function useTheme(): ThemeContextValue {
  const ctx = useContext(ThemeContext);
  if (!ctx) throw new Error("useTheme must be used within ThemeProvider");
  return ctx;
}
