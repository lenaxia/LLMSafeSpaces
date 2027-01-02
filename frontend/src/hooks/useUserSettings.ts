import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { settingsApi } from "../api/settings";

const STORAGE_KEY = "llmsafespaces_user_settings";

// --- Shared in-memory store (singleton) ---

type Listener = () => void;

let cache: Record<string, unknown> = loadFromStorage();
const listeners: Set<Listener> = new Set();

function loadFromStorage(): Record<string, unknown> {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    return raw ? JSON.parse(raw) : {};
  } catch {
    return {};
  }
}

function getSnapshot(): Record<string, unknown> {
  return cache;
}

function subscribe(listener: Listener): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function notify() {
  for (const l of listeners) l();
}

function updateCache(next: Record<string, unknown>) {
  cache = next;
  localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
  notify();
}

// --- Optimistic-write bookkeeping (per key) ---
//
// While writes to a key are in flight, `confirmed` holds the value the server
// is known to hold: the baseline when the first write started, replaced by
// each accepted write that is newer (by issue order) than the last accepted
// one. When the key's last in-flight write settles, the store is reconciled
// to it. A rejected write therefore never leaves an unaccepted value behind,
// even when same-key writes race (theme "Dark" then "System", both rejected).

type Confirmed = { has: boolean; value: unknown; seq: number };
const confirmed = new Map<string, Confirmed>();
const inflight = new Map<string, number>();
const lastSeq = new Map<string, number>();

function resetWriteTracking() {
  confirmed.clear();
  inflight.clear();
  lastSeq.clear();
}

/** A server snapshot replaced the store: it is the new baseline for keys
 * with writes still in flight (a newer accepted write still wins). */
function rebaseConfirmed(settings: Record<string, unknown>) {
  for (const [key, c] of confirmed) {
    confirmed.set(key, { has: key in settings, value: settings[key], seq: c.seq });
  }
}

/** Reset internal cache from localStorage. Exported for test isolation. */
export function _resetStoreFromStorage() {
  resetWriteTracking();
  cache = loadFromStorage();
  notify();
}

/** Update the shared store directly. Used by UserSettingsSync to load the
 * server values at app start. */
export function _updateSettingsCache(settings: Record<string, unknown>) {
  rebaseConfirmed(settings);
  updateCache(settings);
}

function settleWrite(key: string) {
  const left = (inflight.get(key) ?? 1) - 1;
  if (left > 0) {
    inflight.set(key, left);
    return;
  }
  inflight.delete(key);
  const c = confirmed.get(key);
  confirmed.delete(key);
  if (!c) return;
  const next = { ...cache };
  if (c.has) next[key] = c.value;
  else delete next[key];
  if (next[key] !== cache[key] || (key in next) !== (key in cache)) updateCache(next);
}

/** Optimistic write: update the shared store and PUT. When the key's last
 * in-flight write settles, the store holds the newest value the server
 * accepted (or the pre-write value, or its absence, if none was). */
async function writeSetting(key: string, value: unknown): Promise<void> {
  if (!inflight.has(key)) {
    confirmed.set(key, { has: key in cache, value: cache[key], seq: 0 });
  }
  inflight.set(key, (inflight.get(key) ?? 0) + 1);
  const seq = (lastSeq.get(key) ?? 0) + 1;
  lastSeq.set(key, seq);
  updateCache({ ...cache, [key]: value });
  try {
    await settingsApi.setUserSetting(key, value);
    const c = confirmed.get(key);
    if (c && seq > c.seq) confirmed.set(key, { has: true, value, seq });
  } finally {
    settleWrite(key);
  }
}

// --- Hooks ---

/** Reads user settings with localStorage-first strategy (instant render, API sync on mount).
 * All consumers share the same reactive state — changes propagate immediately. */
export function useUserSettings() {
  const settings = useSyncExternalStore(subscribe, getSnapshot);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    settingsApi.getUserSettings()
      .then((res) => { rebaseConfirmed(res.settings); updateCache(res.settings); })
      .catch(() => {}) // Use cached values on failure
      .finally(() => setLoading(false));
  }, []);

  const setSetting = useCallback((key: string, value: unknown) => writeSetting(key, value), []);

  return { settings, loading, setSetting };
}

/** Reactive single-setting hook. Re-renders when the setting changes anywhere in the app. */
export function useUserSetting<T>(key: string, defaultValue: T): T {
  const settings = useSyncExternalStore(subscribe, getSnapshot);
  return (settings[key] as T) ?? defaultValue;
}

/** Write a single user setting: optimistic local update + API persist,
 * rolled back on rejection. Same contract as useUserSettings().setSetting
 * without the mount fetch. */
export async function setUserSetting(key: string, value: unknown): Promise<void> {
  await writeSetting(key, value);
}
