import { AlertTriangle, Info, Wifi } from "lucide-react";
import type { CredentialState, AgentHealth, RelayCredentials } from "../../api/types";

interface Props {
  credentialState?: CredentialState;
  relayCredentials?: RelayCredentials;
  agentHealth?: AgentHealth;
}

// Relay-only key delivery: "delivered" (the API's CredentialsDelivered)
// predicts whether AI calls work, so it leads; "staged" (the controller's
// CredentialsStaged) is shown as the staging-side detail. A staged=True
// workspace whose last batch delivered nothing must never read as fine.
function relayLabels(relay?: RelayCredentials): string[] {
  if (!relay) return [];
  const rows: string[] = [];
  const { delivered, staged } = relay;
  if (delivered?.status === "False") {
    rows.push(
      delivered.reason === "relay_fallback_delivery"
        ? "Relay credentials not delivered — this workspace is running on the raw-key fallback (migration mode)"
        : `AI credentials not delivered to this workspace (${delivered.reason ?? "unknown"}) — AI calls will fail until delivery recovers`,
    );
  }
  if (staged?.status === "False") {
    rows.push(
      `Credential staging failed (${staged.reason ?? "unknown"})${
        delivered?.status === "True" ? " — the last delivered credentials stay in use" : ""
      }`,
    );
  }
  return rows;
}

function credentialLabel(state?: CredentialState) {
  if (!state || state.available) return null;
  if (state.reason === "NotChecked") return null;
  if (state.reason === "CredentialSecretNotFound") {
    return {
      icon: Info,
      node: (
        <>
          No providers configured, using Opencode Zen free models.{" "}
          <a
            href="https://opencode.ai"
            target="_blank"
            rel="noopener noreferrer"
            className="underline hover:text-yellow-800 dark:hover:text-yellow-300"
          >
            Click here to learn more
          </a>
        </>
      ),
    };
  }
  const reasons: Record<string, string> = {
    CredentialEmpty: "Credentials are empty",
    CredentialInvalid: "Credentials are invalid",
    CredentialCheckError: "Credential check failed",
    CredentialValidationError: "Credential validation failed",
  };
  const label = reasons[state.reason ?? ""] ?? state.message;
  if (!label) return null;
  return { icon: AlertTriangle, node: label };
}

function agentLabel(health?: AgentHealth) {
  if (!health) return null;
  if (health.status === "Healthy") {
    // Healthy with warnings (e.g. default model unresolvable — incident
    // 2026-08-16) must still surface: the agent is fine but running
    // degraded, and silently substituting the model breaks user intent.
    return health.warnings?.length ? health.warnings : null;
  }
  // The backend appends "; warnings: ..." to the condition message; the
  // structured warnings render as their own rows (warningRows below), so
  // strip the suffix here to avoid duplication.
  const message = health.message?.split("; warnings: ")[0];
  const labels: Record<string, string> = {
    Degraded: message || "Agent degraded — no providers connected",
    Unhealthy: message || "Agent is unhealthy",
    Unknown: "Agent health unknown",
  };
  return labels[health.status] ?? message ?? null;
}

// Warning rows render for ANY status: the API parses the structured
// warnings field from the condition regardless of health state (a
// Degraded agent can also carry a model-resolution warning). The status
// label itself comes from agentLabel.
function warningRows(health?: AgentHealth): string[] {
  return health?.warnings ?? [];
}

export function HealthBanner({ credentialState, relayCredentials, agentHealth }: Props) {
  const credIssue = credentialLabel(credentialState);
  const relayRows = relayLabels(relayCredentials);
  const agentIssues = agentLabel(agentHealth);
  const agentNodes = Array.isArray(agentIssues) ? agentIssues : agentIssues ? [agentIssues] : [];
  const warnings = warningRows(agentHealth);
  const degraded = agentHealth?.status === "Degraded";

  if (!credIssue && relayRows.length === 0 && agentNodes.length === 0 && warnings.length === 0) return null;

  return (
    <div className="flex flex-col gap-1 border-b border-border bg-yellow-500/5 px-4 py-2 text-sm">
      {credIssue && (
        <div className="flex items-center gap-2 text-yellow-600 dark:text-yellow-400">
          <credIssue.icon className="h-3.5 w-3.5 flex-shrink-0" />
          {credIssue.node}
        </div>
      )}
      {relayRows.map((row) => (
        <div
          key={`relay-${row}`}
          className="flex items-center gap-2 text-yellow-600 dark:text-yellow-400"
        >
          <AlertTriangle className="h-3.5 w-3.5 flex-shrink-0" />
          <span>{row}</span>
        </div>
      ))}
      {agentNodes.map((node) => (
        <div
          key={node}
          className="flex items-center gap-2 text-yellow-600 dark:text-yellow-400"
        >
          {degraded ? (
            <Wifi className="h-3.5 w-3.5 flex-shrink-0" />
          ) : (
            <AlertTriangle className="h-3.5 w-3.5 flex-shrink-0" />
          )}
          <span>{node}</span>
        </div>
      ))}
      {warnings
        .filter((w) => !agentNodes.includes(w))
        .map((w) => (
          <div
            key={`warn-${w}`}
            className="flex items-center gap-2 text-yellow-600 dark:text-yellow-400"
          >
            <AlertTriangle className="h-3.5 w-3.5 flex-shrink-0" />
            <span>{w}</span>
          </div>
        ))}
    </div>
  );
}
