import { useEffect, useState } from "react";
import { ApiClientError } from "../api/client";
import { settingsApi, type SettingDef } from "../api/settings";
import { SettingsForm } from "../components/settings/SettingsForm";
import { HarnessesControl, HARNESS_SETTING_KEY } from "../components/platform-admin/HarnessesControl";
import { Button } from "../components/ui/Button";
import { Spinner } from "../components/ui/Spinner";
import { useToast } from "../providers/ToastProvider";
import { useConfirmDialog } from "../hooks/useConfirmDialog";

export function AdminSettingsPage() {
  const [schema, setSchema] = useState<SettingDef[]>([]);
  const [values, setValues] = useState<Record<string, unknown>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const { toast } = useToast();

  const [testRecipient, setTestRecipient] = useState("");
  const [sendingTest, setSendingTest] = useState(false);
  const [applyingDefaults, setApplyingDefaults] = useState(false);
  const { confirm, dialog } = useConfirmDialog();

  // Settings audit S2: auto-suspend / TTL / CPU / memory are copied into a
  // workspace at create — this is how an admin pushes a changed default to
  // the workspaces that already exist.
  const hasWorkspaceDefaults = schema.some((s) => s.category === "Auto-Suspend");

  const hasEmailSection = schema.some((s) => s.category === "Email");
  // harness.enabled gets its dedicated control (registry list, opencode
  // locked) instead of the generic free-text tag list.
  const harnessDef = schema.find((s) => s.key === HARNESS_SETTING_KEY);
  const genericSchema = harnessDef ? schema.filter((s) => s.key !== HARNESS_SETTING_KEY) : schema;

  useEffect(() => {
    async function load() {
      try {
        const [schemaRes, valuesRes] = await Promise.all([
          settingsApi.getAdminSchema(),
          settingsApi.getAdminSettings(),
        ]);
        setSchema(schemaRes.settings);
        setValues(valuesRes.settings);
      } catch (e: unknown) {
        if (e instanceof ApiClientError && e.status === 404) {
          setError("not-admin");
        } else {
          setError(e instanceof Error ? e.message : "Failed to load settings");
        }
      } finally {
        setLoading(false);
      }
    }
    load();
  }, []);

  const handleSave = async (key: string, value: unknown) => {
    try {
      // The PUT echoes the value as STORED (normalized server-side —
      // e.g. harness.enabled keeps opencode, registry order).
      const res = await settingsApi.setAdminSetting(key, value);
      const stored = res && "value" in res ? res.value : value;
      setValues((prev) => ({ ...prev, [key]: stored }));
    } catch (e: unknown) {
      toast(e instanceof Error ? e.message : "Failed to save setting", "error");
      throw e;
    }
  };

  const handleTestSend = async () => {
    if (!testRecipient.trim()) {
      toast("Enter a recipient email address", "error");
      return;
    }
    setSendingTest(true);
    try {
      const res = await settingsApi.testEmailSend(testRecipient.trim());
      if (res.sent) {
        toast(`Test email sent to ${testRecipient.trim()} via ${res.provider}`, "success");
      } else {
        toast(`Email provider is ${res.provider} (noop) — no email was sent. Configure SES to send real email.`, "error");
      }
    } catch (e: unknown) {
      const msg = e instanceof ApiClientError ? e.body.error : e instanceof Error ? e.message : "Test send failed";
      toast(msg, "error");
    } finally {
      setSendingTest(false);
    }
  };

  const handleApplyDefaults = () => {
    confirm({
      title: "Apply defaults to existing workspaces?",
      description:
        "The current auto-suspend, delete-after-suspend, CPU and memory (guaranteed and maximum) defaults overwrite each existing workspace's values. Workspaces given a custom size keep their CPU and memory.",
      note:
        "CPU and memory take effect at each workspace's next start; no running workspace is restarted. " +
        "Lowering delete-after-suspend deletes, at once, every workspace already suspended for longer than the new value (unless board work still targets it).",
      confirmLabel: "Apply defaults",
      onConfirm: () => { void runApplyDefaults(); },
    });
  };

  const runApplyDefaults = async () => {
    setApplyingDefaults(true);
    try {
      const res = await settingsApi.applyWorkspaceDefaults();
      const parts = [`${res.updated} updated`, `${res.unchanged} already current`];
      if (res.skipped > 0) parts.push(`${res.skipped} skipped (deleting)`);
      if (res.resourcesKept > 0) parts.push(`${res.resourcesKept} kept their custom CPU/memory`);
      if (res.failed.length > 0) {
        toast(`Defaults applied with failures: ${parts.join(", ")}, ${res.failed.length} failed (${res.failed.map((f) => f.workspaceId).join(", ")})`, "error");
      } else {
        toast(`Defaults applied: ${parts.join(", ")}`, "success");
      }
    } catch (e: unknown) {
      const msg = e instanceof ApiClientError ? e.body.error : e instanceof Error ? e.message : "Apply defaults failed";
      toast(msg, "error");
    } finally {
      setApplyingDefaults(false);
    }
  };

  if (loading) return <div className="flex justify-center p-8"><Spinner /></div>;
  if (error === "not-admin") return <p className="text-sm text-muted-foreground p-4">Admin access required. Contact your instance administrator.</p>;
  if (error) return <p className="text-destructive p-4">{error}</p>;

  return (
    <div className="max-w-3xl mx-auto">
      <h1 className="text-lg font-semibold mb-6">Instance Settings</h1>
      <SettingsForm schema={genericSchema} values={values} onSave={handleSave} />

      {harnessDef && (
        <HarnessesControl
          def={harnessDef}
          value={values[HARNESS_SETTING_KEY] ?? harnessDef.default}
          onSave={handleSave}
        />
      )}

      {hasWorkspaceDefaults && (
        <section className="mt-8">
          <h3 className="mb-3 text-sm font-semibold text-muted-foreground uppercase tracking-wide">
            Existing Workspaces
          </h3>
          <div className="rounded-md border border-border p-4 flex flex-col sm:flex-row sm:items-center gap-3">
            <p className="text-xs text-muted-foreground flex-1">
              Auto-suspend, delete-after-suspend, CPU and memory settings are copied into a workspace when it is
              created. Apply defaults pushes the current values to every existing workspace (a workspace given a
              custom size keeps its CPU and memory). CPU and memory take effect at each workspace&apos;s next start;
              no running workspace is restarted.
            </p>
            <Button size="sm" onClick={handleApplyDefaults} disabled={applyingDefaults}>
              {applyingDefaults ? "Applying..." : "Apply defaults"}
            </Button>
          </div>
        </section>
      )}

      {dialog}

      {hasEmailSection && (
        <section className="mt-8">
          <h3 className="mb-3 text-sm font-semibold text-muted-foreground uppercase tracking-wide">
            Email Test
          </h3>
          <div className="rounded-md border border-border p-4">
            <p className="text-xs text-muted-foreground mb-3">
              Send a test email to verify the configured email provider (SES) is working end-to-end.
            </p>
            <div className="flex gap-2">
              <input
                type="email"
                placeholder="recipient@example.com"
                value={testRecipient}
                onChange={(e) => setTestRecipient(e.target.value)}
                onKeyDown={(e) => { if (e.key === "Enter" && !sendingTest) handleTestSend(); }}
                disabled={sendingTest}
                className="h-8 flex-1 rounded-md border border-border bg-background px-3 text-sm focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-50"
              />
              <Button size="sm" onClick={handleTestSend} disabled={sendingTest}>
                {sendingTest ? "Sending..." : "Send Test Email"}
              </Button>
            </div>
          </div>
        </section>
      )}
    </div>
  );
}
