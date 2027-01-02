/** Workspace resource quantities (explicit workspace limits, design
 * NNNN_2026-12-27_explicit-workspace-limits).
 *
 * Mirrors pkg/settings/resources.go CPUMillis / MemoryMi exactly: the
 * same accept-set as the settings patterns, the CRD and the webhook
 * (CPU: "500m" or decimal cores "4.0" — plain integers are rejected;
 * memory: positive integer with Ki/Mi/Gi). Returns null when the value
 * is not in the accept-set. */

const CPU_RE = /^([1-9][0-9]*m|[1-9][0-9]*\.[0-9]+|0\.[0-9]*[1-9][0-9]*)$/;
const MEMORY_RE = /^([1-9][0-9]*)(Ki|Mi|Gi)$/;

export function cpuMillis(value: string): number | null {
  if (!CPU_RE.test(value)) return null;
  if (value.endsWith("m")) return Number(value.slice(0, -1));
  const [whole, frac = ""] = value.split(".");
  const f = (frac + "000").slice(0, 3);
  return Number(whole) * 1000 + Number(f);
}

export function memoryMi(value: string): number | null {
  const m = MEMORY_RE.exec(value);
  if (!m) return null;
  const n = Number(m[1]);
  switch (m[2]) {
    case "Ki":
      return Math.max(Math.ceil(n / 1024), 1);
    case "Gi":
      return n * 1024;
    default:
      return n;
  }
}

/** Packing ratio = maximum ÷ guaranteed. null when either side does not
 * parse. A ratio of 1 is Guaranteed QoS (no overcommit). */
export function packingRatio(
  kind: "cpu" | "memory",
  guaranteed: string,
  maximum: string,
): number | null {
  const parse = kind === "cpu" ? cpuMillis : memoryMi;
  const g = parse(guaranteed);
  const m = parse(maximum);
  if (g === null || m === null || g === 0) return null;
  return m / g;
}

/** "8×", "2.5×", "1× (no overcommit)". */
export function formatRatio(ratio: number): string {
  const r = Number.isInteger(ratio) ? String(ratio) : ratio.toFixed(2).replace(/0+$/, "").replace(/\.$/, "");
  return ratio === 1 ? `${r}× (no overcommit)` : `${r}×`;
}

export interface ResourceIssue {
  field: "cpu" | "cpuLimit" | "memory" | "memoryLimit";
  message: string;
}

/** Client-side twin of settings.ValidateWorkspaceResources (the server
 * stays authoritative — this only gives immediate feedback). */
export function validateResources(
  r: { cpu: string; cpuLimit: string; memory: string; memoryLimit: string },
  caps: { maxCPUMillicores: number; maxMemoryMi: number },
): ResourceIssue | null {
  const cpu = cpuMillis(r.cpu);
  const cpuLimit = cpuMillis(r.cpuLimit);
  const mem = memoryMi(r.memory);
  const memLimit = memoryMi(r.memoryLimit);
  if (cpu === null) return { field: "cpu", message: "Guaranteed CPU must be millicores (500m) or decimal cores (1.0)" };
  if (cpuLimit === null) return { field: "cpuLimit", message: "Maximum CPU must be millicores (4000m) or decimal cores (4.0)" };
  if (mem === null) return { field: "memory", message: "Guaranteed memory must be an integer with Ki, Mi or Gi (e.g. 2Gi)" };
  if (memLimit === null) return { field: "memoryLimit", message: "Maximum memory must be an integer with Ki, Mi or Gi (e.g. 16Gi)" };
  if (caps.maxCPUMillicores > 0 && cpuLimit > caps.maxCPUMillicores)
    return { field: "cpuLimit", message: `Maximum CPU exceeds the cluster maximum ${caps.maxCPUMillicores}m` };
  if (caps.maxCPUMillicores > 0 && cpu > caps.maxCPUMillicores)
    return { field: "cpu", message: `Guaranteed CPU exceeds the cluster maximum ${caps.maxCPUMillicores}m` };
  if (caps.maxMemoryMi > 0 && memLimit > caps.maxMemoryMi)
    return { field: "memoryLimit", message: `Maximum memory exceeds the cluster maximum ${caps.maxMemoryMi}Mi` };
  if (caps.maxMemoryMi > 0 && mem > caps.maxMemoryMi)
    return { field: "memory", message: `Guaranteed memory exceeds the cluster maximum ${caps.maxMemoryMi}Mi` };
  if (cpuLimit < cpu) return { field: "cpuLimit", message: "Maximum CPU must be at least the guaranteed CPU" };
  if (memLimit < mem) return { field: "memoryLimit", message: "Maximum memory must be at least the guaranteed memory" };
  return null;
}

const STORAGE_RE = /^([1-9][0-9]*)(Gi|Mi)$/;

/** Storage size in Mi (the CRD/webhook accept-set: Gi or Mi); null when
 * the value does not parse. */
export function storageMi(value: string): number | null {
  const m = STORAGE_RE.exec(value);
  if (!m) return null;
  const n = Number(m[1]);
  return m[2] === "Gi" ? n * 1024 : n;
}

/** Client-side twin of the grow-only storage check (the server stays
 * authoritative): a valid size, not below the current size, within the
 * effective cap (maxStorageGi, 0 = uncapped). */
export function validateStorageGrow(next: string, current: string, maxStorageGi: number): string | null {
  const nextMi = storageMi(next);
  if (nextMi === null) return "Disk size must be an integer with Gi or Mi (e.g. 60Gi)";
  const curMi = storageMi(current);
  if (curMi !== null && nextMi < curMi) return `Disk size cannot shrink below the current ${current}`;
  if (maxStorageGi > 0 && nextMi > maxStorageGi * 1024) return `Disk size exceeds the maximum ${maxStorageGi}Gi`;
  return null;
}

/** The disk-usage ratio at which the workspace suggests an online grow. */
export const DISK_GROW_HINT_RATIO = 0.85;

/** True when the workspace's size is below the effective cap (or the cap
 * is unset) — i.e. a grow is possible. */
export function canGrowStorage(current: string, maxStorageGi: number): boolean {
  const curMi = storageMi(current);
  if (curMi === null) return false;
  return maxStorageGi <= 0 || curMi < maxStorageGi * 1024;
}
