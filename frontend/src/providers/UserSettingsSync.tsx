import { useEffect } from "react";
import { settingsApi } from "../api/settings";
import { _updateSettingsCache } from "../hooks/useUserSettings";
import { useAuth } from "./AuthProvider";

/** Loads the signed-in user's server settings into the shared store once per
 * login, so every reader (ThemeProvider's appearance, Composer's sendOnEnter,
 * …) sees the server values at app load on a fresh device. Keyed on the
 * authenticated user: the session cookie is HttpOnly and cannot gate this. */
export function UserSettingsSync() {
  const { user } = useAuth();
  const userId = user?.id ?? null;

  useEffect(() => {
    if (!userId) return;
    let cancelled = false;
    settingsApi
      .getUserSettings()
      .then((res) => {
        if (!cancelled) _updateSettingsCache(res.settings);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [userId]);

  return null;
}
