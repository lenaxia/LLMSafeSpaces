import { formatRatio, packingRatio } from "../../lib/resourceQuantity";

/** Explicit workspace limits (design NNNN_2026-12-27_explicit-workspace-limits):
 * the admin settings page shows the derived packing ratio
 * (maximum ÷ guaranteed) next to the four resource defaults, so the
 * deliberate overcommit is visible instead of a hidden multiplier. */
export const RESOURCE_KEYS = {
  cpu: "workspace.defaultResources.cpu",
  cpuLimit: "workspace.defaultResources.cpuLimit",
  memory: "workspace.defaultResources.memory",
  memoryLimit: "workspace.defaultResources.memoryLimit",
} as const;

interface Props {
  /** Effective values (saved value ?? schema default) by key. */
  value: (key: string) => unknown;
}

function line(kind: "cpu" | "memory", guaranteed: unknown, maximum: unknown) {
  const g = typeof guaranteed === "string" ? guaranteed : "";
  const m = typeof maximum === "string" ? maximum : "";
  const ratio = packingRatio(kind, g, m);
  const label = kind === "cpu" ? "CPU" : "Memory";
  if (ratio === null) {
    return { label, text: `${m || "?"} ÷ ${g || "?"} — not computable`, warn: true };
  }
  if (ratio < 1) {
    return { label, text: `${m} ÷ ${g} — maximum is below guaranteed (invalid)`, warn: true };
  }
  return { label, text: `${formatRatio(ratio)} (${m} maximum ÷ ${g} guaranteed)`, warn: false };
}

export function ResourcePackingSummary({ value }: Props) {
  const rows = [
    line("memory", value(RESOURCE_KEYS.memory), value(RESOURCE_KEYS.memoryLimit)),
    line("cpu", value(RESOURCE_KEYS.cpu), value(RESOURCE_KEYS.cpuLimit)),
  ];
  return (
    <div className="px-4 py-3 bg-muted/30" data-testid="resource-packing-summary">
      <div className="text-sm font-medium">Packing ratio (maximum ÷ guaranteed)</div>
      <ul className="mt-1 space-y-0.5">
        {rows.map((r) => (
          <li
            key={r.label}
            data-testid={`packing-ratio-${r.label.toLowerCase()}`}
            className={"text-xs " + (r.warn ? "text-destructive" : "text-muted-foreground")}
          >
            <span className="font-medium">{r.label}:</span> {r.text}
          </li>
        ))}
      </ul>
      <p className="text-xs text-muted-foreground mt-1">
        Nodes are packed by the guaranteed values; a workspace can burst up to its maximum when the node has room.
        Under node memory pressure, workspaces furthest above their guaranteed memory are evicted first.
        Changes apply to new workspaces; existing ones adopt them on Refresh compute (a workspace sized larger keeps its size).
      </p>
    </div>
  );
}
