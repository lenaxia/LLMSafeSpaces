import { useEffect, useState } from "react";
import {
  workspacesApi,
  type WorkspaceResourceValues,
  type WorkspaceResourcesResult,
} from "../../api/workspaces";
import { formatRatio, packingRatio, validateResources, validateStorageGrow } from "../../lib/resourceQuantity";
import { normalizeSettingValue } from "../../lib/settingsNormalize";

/** Per-workspace resize (explicit workspace limits, design
 * NNNN_2026-12-27_explicit-workspace-limits). Owner/org-admin edits the
 * workspace's guaranteed + maximum CPU and memory, bounded by the cluster
 * caps the API reports; the PATCH never restarts the pod — the values
 * apply on the next restart, and the UI says so. Self-contained (own
 * load + save) so a 422 from the resize never blocks the drawer's other
 * settings. */

const FIELDS: { key: keyof WorkspaceResourceValues; label: string; hint: string; normalizeAs: string }[] = [
  { key: "memory", label: "Guaranteed memory", hint: "What the scheduler packs by", normalizeAs: "workspace.defaultResources.memory" },
  { key: "memoryLimit", label: "Maximum memory", hint: "What the workspace can use", normalizeAs: "workspace.defaultResources.memoryLimit" },
  { key: "cpu", label: "Guaranteed CPU", hint: "e.g. 500m or 1.0", normalizeAs: "workspace.defaultResources.cpu" },
  { key: "cpuLimit", label: "Maximum CPU", hint: "e.g. 4.0 or 4000m", normalizeAs: "workspace.defaultResources.cpuLimit" },
];

function isResult(v: unknown): v is WorkspaceResourcesResult {
  return !!v && typeof v === "object" && "resources" in v && !!(v as WorkspaceResourcesResult).resources;
}

export function WorkspaceResourcesSection({ workspaceId, open }: { workspaceId: string; open: boolean }) {
  const [data, setData] = useState<WorkspaceResourcesResult | null>(null);
  const [form, setForm] = useState<WorkspaceResourceValues | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState(false);
  const [storageInput, setStorageInput] = useState("");
  const [growing, setGrowing] = useState(false);
  const [storageError, setStorageError] = useState<string | null>(null);
  const [storageGrown, setStorageGrown] = useState(false);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setError(null);
    setSaved(false);
    workspacesApi
      .getResources(workspaceId)
      .then((res) => {
        if (cancelled || !isResult(res)) return;
        setData(res);
        setForm({ ...res.resources });
        setStorageInput(res.storageSize ?? "");
      })
      .catch(() => {
        if (!cancelled) setData(null);
      });
    return () => {
      cancelled = true;
    };
  }, [open, workspaceId]);

  if (!data || !form) return null;

  const caps = { maxCPUMillicores: data.maxCPUMillicores, maxMemoryMi: data.maxMemoryMi };
  const normalized: WorkspaceResourceValues = {
    cpu: normalizeSettingValue("workspace.defaultResources.cpu", form.cpu.trim()),
    cpuLimit: normalizeSettingValue("workspace.defaultResources.cpuLimit", form.cpuLimit.trim()),
    memory: normalizeSettingValue("workspace.defaultResources.memory", form.memory.trim()),
    memoryLimit: normalizeSettingValue("workspace.defaultResources.memoryLimit", form.memoryLimit.trim()),
  };
  const issue = validateResources(normalized, caps);
  const changed = (Object.keys(normalized) as (keyof WorkspaceResourceValues)[]).filter(
    (k) => normalized[k] !== data.resources[k],
  );
  const memRatio = packingRatio("memory", normalized.memory, normalized.memoryLimit);
  const cpuRatio = packingRatio("cpu", normalized.cpu, normalized.cpuLimit);

  const apply = async (body: Parameters<typeof workspacesApi.updateResources>[1]) => {
    setSaving(true);
    setError(null);
    setSaved(false);
    try {
      const res = await workspacesApi.updateResources(workspaceId, body);
      if (isResult(res)) {
        setData(res);
        setForm({ ...res.resources });
      }
      setSaved(true);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : "Resize failed");
    } finally {
      setSaving(false);
    }
  };

  const storageNext = normalizeSettingValue("workspace.defaultStorageSize", storageInput.trim());
  const storageChanged = !!data.storageSize && storageNext !== data.storageSize;
  const storageIssue = storageChanged ? validateStorageGrow(storageNext, data.storageSize, data.maxStorageGi) : null;

  const grow = async () => {
    setGrowing(true);
    setStorageError(null);
    setStorageGrown(false);
    try {
      const res = await workspacesApi.growStorage(workspaceId, storageNext);
      setData({ ...data, storageSize: res.storageSize, maxStorageGi: res.maxStorageGi });
      setStorageInput(res.storageSize);
      setStorageGrown(true);
    } catch (e: unknown) {
      setStorageError(e instanceof Error ? e.message : "Disk grow failed");
    } finally {
      setGrowing(false);
    }
  };

  const save = () => {
    const body: Partial<WorkspaceResourceValues> = {};
    for (const k of changed) body[k] = normalized[k];
    void apply(body);
  };

  return (
    <div className="border-t border-border pt-4" data-testid="workspace-resources-section">
      <label className="text-sm font-medium">Resources</label>
      <p className="text-xs text-muted-foreground mb-3">
        Changes apply on the next restart — the running workspace is not restarted.
        {data.custom ? " Custom for this workspace (Refresh compute keeps them)." : " Using the platform defaults."}
      </p>
      <div className="grid grid-cols-2 gap-2">
        {FIELDS.map((f) => (
          <label key={f.key} className="flex flex-col gap-0.5 text-xs">
            <span className="font-medium">{f.label}</span>
            <input
              aria-label={f.label}
              type="text"
              value={form[f.key]}
              onChange={(e) => {
                setForm({ ...form, [f.key]: e.target.value });
                setSaved(false);
              }}
              aria-invalid={issue?.field === f.key ? "true" : undefined}
              className={
                "rounded-md border bg-background px-2 py-1 text-sm " +
                (issue?.field === f.key ? "border-destructive" : "border-border")
              }
            />
            <span className="text-muted-foreground">{f.hint}</span>
          </label>
        ))}
      </div>
      <p className="text-xs text-muted-foreground mt-2" data-testid="workspace-resources-ratio">
        Packing ratio: memory {memRatio !== null ? formatRatio(memRatio) : "—"}, CPU {cpuRatio !== null ? formatRatio(cpuRatio) : "—"}.
        {(data.maxMemoryMi > 0 || data.maxCPUMillicores > 0) &&
          ` Cluster maximum: ${data.maxMemoryMi > 0 ? `${data.maxMemoryMi / 1024}Gi` : "∞"} memory, ${data.maxCPUMillicores > 0 ? `${data.maxCPUMillicores / 1000}` : "∞"} CPU.`}
      </p>
      {issue && (
        <p role="alert" className="text-xs text-destructive mt-1">
          {issue.message}
        </p>
      )}
      {error && (
        <p role="alert" className="text-xs text-destructive mt-1" data-testid="workspace-resources-error">
          {error}
        </p>
      )}
      {saved && !error && (
        <p className="text-xs text-muted-foreground mt-1" data-testid="workspace-resources-saved">
          Saved — applies on the next restart.
        </p>
      )}
      <div className="mt-2 flex gap-2">
        <button
          type="button"
          onClick={save}
          disabled={saving || !!issue || changed.length === 0}
          className="rounded-md bg-primary px-3 py-1 text-xs text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
        >
          {saving ? "Applying..." : "Apply on next restart"}
        </button>
        {data.custom && (
          <button
            type="button"
            onClick={() => void apply({ resetToDefaults: true })}
            disabled={saving}
            className="rounded-md border border-border px-3 py-1 text-xs hover:bg-accent disabled:opacity-50"
          >
            Reset to defaults
          </button>
        )}
      </div>
      {data.storageSize && (
        <div className="mt-4" data-testid="workspace-storage-grow">
          <label className="flex flex-col gap-0.5 text-xs">
            <span className="font-medium">Disk size</span>
            <input
              aria-label="Disk size"
              type="text"
              value={storageInput}
              onChange={(e) => {
                setStorageInput(e.target.value);
                setStorageGrown(false);
              }}
              aria-invalid={storageIssue ? "true" : undefined}
              className={
                "rounded-md border bg-background px-2 py-1 text-sm " +
                (storageIssue ? "border-destructive" : "border-border")
              }
            />
            <span className="text-muted-foreground">
              Grows online — no restart. Grow-only{data.maxStorageGi > 0 ? `, up to ${data.maxStorageGi}Gi` : ""}.
            </span>
          </label>
          {storageIssue && (
            <p role="alert" className="text-xs text-destructive mt-1">
              {storageIssue}
            </p>
          )}
          {storageError && (
            <p role="alert" className="text-xs text-destructive mt-1" data-testid="workspace-storage-error">
              {storageError}
            </p>
          )}
          {storageGrown && !storageError && (
            <p className="text-xs text-muted-foreground mt-1" data-testid="workspace-storage-grown">
              Disk grow requested — the volume expands in the background.
            </p>
          )}
          <button
            type="button"
            onClick={() => void grow()}
            disabled={growing || !storageChanged || !!storageIssue}
            className="mt-2 rounded-md bg-primary px-3 py-1 text-xs text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
          >
            {growing ? "Growing..." : "Grow disk"}
          </button>
        </div>
      )}
    </div>
  );
}
