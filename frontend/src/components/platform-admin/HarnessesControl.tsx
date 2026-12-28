// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// The platform-admin Harnesses control (tsk-torrid-sapling-kicks).
// Which coding-agent harnesses the new-workspace picker offers is the
// instance setting harness.enabled. Before this control the generic
// settings form rendered it as a free-text tag list (any typo saved,
// then silently ignored on read) and nothing showed whether a deployed
// harness such as pi was actually offered.
//
// Contract:
//   - every registry harness is listed (the schema's `enum` — the
//     backend's harness registry — enriched by GET /api/v1/harnesses
//     for descriptions and the live effective list);
//   - `locked` harnesses (opencode) are shown always-on and cannot be
//     toggled off;
//   - Save writes the FULL list through the existing admin settings PUT
//     (the parent's onSave — the same path every other setting uses),
//     then re-reads the catalog and shows the effective list;
//   - workspaces that are already bound keep their harness (verified in
//     api/internal/services/workspace/harness_binding.go: the enabled
//     set is consulted only for born-unbound binds; a bound workspace's
//     bind/session paths never read it).

import { useCallback, useEffect, useMemo, useState } from "react";
import type { SettingDef } from "../../api/settings";
import { harnessesApi, type HarnessCatalog } from "../../api/harnesses";
import { Toggle } from "../ui/Toggle";
import { Button } from "../ui/Button";

export const HARNESS_SETTING_KEY = "harness.enabled";

interface HarnessesControlProps {
  def: SettingDef;
  /** The stored harness.enabled value (from GET /admin/settings). */
  value: unknown;
  /** The page's admin-setting save (PUT /admin/settings/:key); rejects on failure. */
  onSave: (key: string, value: unknown) => Promise<void>;
}

function asStringList(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string") : [];
}

export function HarnessesControl({ def, value, onSave }: HarnessesControlProps) {
  const locked = useMemo(() => def.locked ?? [], [def.locked]);
  const readOnly = def.readOnly === true;

  const [catalog, setCatalog] = useState<HarnessCatalog | null>(null);
  const [catalogError, setCatalogError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [savedEffective, setSavedEffective] = useState<string[] | null>(null);

  // The canonical id order: the schema vocabulary (registry order),
  // plus any catalog-only id (a newer API than the cached schema).
  const ids = useMemo(() => {
    const out = [...(def.enum ?? [])];
    for (const h of catalog?.harnesses ?? []) if (!out.includes(h.id)) out.push(h.id);
    return out;
  }, [def.enum, catalog]);

  const stored = useMemo(() => {
    const set = new Set([...locked, ...asStringList(value)]);
    return ids.filter((id) => set.has(id));
  }, [ids, locked, value]);

  // Reset the draft only when the STORED content changes (a save, a
  // reload) — never on a mere re-render or the catalog arriving.
  const storedKey = stored.join(",");
  const [draft, setDraft] = useState<string[]>(stored);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  useEffect(() => { setDraft(stored); }, [storedKey]);

  const loadCatalog = useCallback(async () => {
    try {
      const c = await harnessesApi.list();
      setCatalog(c);
      setCatalogError(null);
      return c;
    } catch (e: unknown) {
      setCatalogError(e instanceof Error ? e.message : "Failed to load the harness catalog");
      return null;
    }
  }, []);
  useEffect(() => { void loadCatalog(); }, [loadCatalog]);

  const dirty = draft.length !== stored.length || draft.some((d, i) => d !== stored[i]);

  const toggle = (id: string, on: boolean) => {
    if (locked.includes(id)) return;
    setSavedEffective(null);
    setSaveError(null);
    const set = new Set(draft);
    if (on) set.add(id);
    else set.delete(id);
    setDraft(ids.filter((x) => set.has(x)));
  };

  const save = async () => {
    setSaving(true);
    setSaveError(null);
    setSavedEffective(null);
    try {
      await onSave(HARNESS_SETTING_KEY, draft);
      const c = await loadCatalog();
      setSavedEffective(c ? c.enabled : draft);
    } catch (e: unknown) {
      setSaveError(e instanceof Error ? e.message : "Failed to save enabled harnesses");
    } finally {
      setSaving(false);
    }
  };

  const describe = (id: string) => catalog?.harnesses.find((h) => h.id === id)?.description ?? "";
  // tsk-crimson-tanker-endures: a harness this deployment's controller
  // cannot deliver is never offered, even when enabled — the reason is
  // shown on its row (never a silent omission).
  const unavailableReason = (id: string) => {
    const e = catalog?.harnesses.find((h) => h.id === id);
    return e && e.deliverable === false ? (e.unavailableReason ?? "not deliverable on this deployment") : "";
  };

  return (
    <section className="mt-8" aria-labelledby="harnesses-heading">
      <h3 id="harnesses-heading" className="mb-3 text-sm font-semibold text-muted-foreground uppercase tracking-wide">
        Harnesses
      </h3>
      <div className="rounded-md border border-border p-4 space-y-3">
        <p className="text-xs text-muted-foreground">
          Choose which coding-agent harnesses are offered when a workspace is created. Existing workspaces keep the
          harness they are already bound to — a harness is chosen once per workspace and never switched — so changes
          here only affect new workspaces (and workspaces that have not picked a harness yet).
        </p>

        {catalog?.fallback && (
          <p role="alert" className="rounded-md bg-amber-500/10 px-2 py-1 text-xs text-amber-700 dark:text-amber-400">
            The harness setting could not be read, so new-workspace pickers are currently offering opencode only —
            any other harness enabled here is hidden until the read recovers.
            {catalog.fallbackReason ? ` (${catalog.fallbackReason})` : ""}
          </p>
        )}
        {catalogError && (
          <p className="text-xs text-muted-foreground">Live harness status unavailable: {catalogError}</p>
        )}
        {readOnly && (
          <p className="text-xs text-muted-foreground">Managed by Helm — edit the Helm values and upgrade to change it.</p>
        )}

        <ul className="divide-y divide-border rounded-md border border-border">
          {ids.map((id) => {
            const isLocked = locked.includes(id);
            const checked = isLocked || draft.includes(id);
            const toggleId = `harness-${id}`;
            return (
              <li key={id} className="flex items-center justify-between gap-4 px-3 py-2" data-testid={`harness-row-${id}`}>
                <div className="min-w-0">
                  <div className="flex items-center gap-2">
                    <label htmlFor={toggleId} className="text-sm font-medium">{id}</label>
                    {isLocked && (
                      <span className="inline-flex items-center rounded-md bg-muted px-1.5 py-0.5 text-xs font-medium text-muted-foreground">
                        Always on
                      </span>
                    )}
                    {unavailableReason(id) && (
                      <span className="inline-flex items-center rounded-md bg-amber-500/10 px-1.5 py-0.5 text-xs font-medium text-amber-700 dark:text-amber-400">
                        Unavailable
                      </span>
                    )}
                  </div>
                  {describe(id) && <p className="text-xs text-muted-foreground mt-0.5">{describe(id)}</p>}
                  {unavailableReason(id) && (
                    <p className="text-xs text-amber-700 dark:text-amber-400 mt-0.5" data-testid={`harness-unavailable-${id}`}>
                      Not offered for new workspaces: {unavailableReason(id)}
                    </p>
                  )}
                </div>
                <Toggle
                  id={toggleId}
                  checked={checked}
                  onCheckedChange={(on) => toggle(id, on)}
                  disabled={isLocked || readOnly || saving}
                />
              </li>
            );
          })}
        </ul>

        <div className="flex items-center gap-3">
          <Button size="sm" onClick={save} disabled={!dirty || saving || readOnly}>
            {saving ? "Saving..." : "Save harnesses"}
          </Button>
          {savedEffective && (
            <span role="status" className="text-xs text-muted-foreground">
              Saved. Offered for new workspaces: {savedEffective.join(", ")}
            </span>
          )}
          {!savedEffective && catalog && !dirty && (
            <span className="text-xs text-muted-foreground">
              Currently offered for new workspaces: {catalog.enabled.join(", ")}
            </span>
          )}
        </div>
        {saveError && (
          <p role="alert" className="text-xs text-destructive">
            {saveError}
          </p>
        )}
      </div>
    </section>
  );
}
