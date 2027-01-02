// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Bedrock-via-IRSA dedicated status panel (follow-up to #2444 —
// "configurable via UX/API/MCP/SDK"). Read-only: this panel never
// writes credentials.bedrockEnabled itself. Enabling/disabling Bedrock
// stays on the generic Tier-2 admin settings surface (Admin Settings →
// Credentials → "Bedrock (IRSA) Enabled") — this panel exists because
// that generic on/off switch cannot show whether the admin credential
// is actually seeded, which models are allowlisted, which region, or
// which IAM role ARN the controller is wired with. See
// api/internal/handlers/bedrock_status.go in the backend repo for the
// full design rationale.

import { useEffect, useState } from "react";
import { bedrockStatusApi, type BedrockStatus } from "../../api/providerCredentials";
import { Cloud, RefreshCw } from "lucide-react";
import { Spinner } from "../ui/Spinner";

export function BedrockStatusPanel() {
  const [status, setStatus] = useState<BedrockStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const load = async () => {
    setLoading(true);
    setError(null);
    try {
      const data = await bedrockStatusApi.get();
      setStatus(data);
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : "Failed to load Bedrock status");
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => { load(); }, []);

  // Not an admin, or the endpoint isn't wired in this deployment — stay
  // silent rather than show an error for a surface the user may not
  // have access to (same posture AdminProviderCredentialsTab takes for
  // "not-admin").
  if (error) return null;

  return (
    <div className="rounded-md border border-border p-4">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">
          <Cloud className="h-4 w-4 text-muted-foreground" />
          <h4 className="text-sm font-medium">AWS Bedrock (IRSA)</h4>
        </div>
        <button
          onClick={load}
          disabled={loading}
          title="Refresh Bedrock status"
          className="flex items-center gap-1 rounded-md border border-border px-2 py-1 text-xs hover:bg-accent disabled:opacity-50"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? "animate-spin" : ""}`} /> Refresh
        </button>
      </div>

      {loading && !status ? (
        <div className="flex justify-center py-4"><Spinner className="h-4 w-4" /></div>
      ) : status ? (
        <div className="mt-3 space-y-2 text-xs">
          <StatusRow label="Status" value={status.enabled ? "Enabled" : "Disabled"} ok={status.enabled} />
          <StatusRow
            label="Admin credential seeded"
            value={status.credentialSeeded ? "Seeded" : "Not seeded"}
            ok={status.credentialSeeded}
          />
          {status.enabled !== status.credentialSeeded && (
            <p className="rounded-md bg-amber-500/10 px-2 py-1 text-[11px] text-amber-700 dark:text-amber-400">
              Enabled and seeded disagree — the Bedrock credential is
              seeded or removed only when the API starts, so a changed
              setting takes effect after the next API restart (roll the
              API Deployment).
            </p>
          )}
          <StatusRow label="Region" value={status.region || "—"} />
          <StatusRow label="IAM role ARN" value={status.roleARN || "—"} mono />
          <StatusRow label="Provider slug" value={status.slug || "—"} mono />
          <div>
            <span className="text-muted-foreground">Allowlisted models</span>
            {status.modelAllowlist.length === 0 ? (
              <p className="mt-0.5 text-muted-foreground">—</p>
            ) : (
              <ul className="mt-0.5 list-disc space-y-0.5 pl-4">
                {status.modelAllowlist.map((m) => (
                  <li key={m} className="font-mono">{m}</li>
                ))}
              </ul>
            )}
          </div>
          <p className="pt-1 text-[11px] text-muted-foreground">
            Enable or disable Bedrock from Admin Settings → Credentials →
            &quot;Bedrock (IRSA) Enabled&quot;. This panel is read-only.
          </p>
        </div>
      ) : null}
    </div>
  );
}

function StatusRow({ label, value, ok, mono }: { label: string; value: string; ok?: boolean; mono?: boolean }) {
  return (
    <div className="flex items-center justify-between gap-4">
      <span className="text-muted-foreground">{label}</span>
      <span
        className={
          (mono ? "font-mono " : "") +
          (ok === true ? "text-green-600 dark:text-green-400" : ok === false ? "text-muted-foreground" : "")
        }
      >
        {value}
      </span>
    </div>
  );
}
