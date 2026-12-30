import { useEffect, useState } from "react";
import { settingsApi, type SettingDef } from "../../api/settings";
import { SettingsForm } from "./SettingsForm";
import { Spinner } from "../ui/Spinner";
import { useToast } from "../../providers/ToastProvider";
import { useUserSettings } from "../../hooks/useUserSettings";

/** Preferences tab. Saving writes the shared user-settings store (one PUT);
 * ThemeProvider applies theme/fontSize/compactMode from that store, so no
 * per-key side effects live here. */
export function UserSettingsTab() {
  const [schema, setSchema] = useState<SettingDef[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const { toast } = useToast();
  const { settings: values, setSetting } = useUserSettings();

  useEffect(() => {
    settingsApi.getUserSchema()
      .then((res) => setSchema(res.settings))
      .catch((e: unknown) => setError(e instanceof Error ? e.message : "Failed to load schema"))
      .finally(() => setLoading(false));
  }, []);

  const handleSave = async (key: string, value: unknown) => {
    try {
      await setSetting(key, value);
    } catch (e: unknown) {
      toast(e instanceof Error ? e.message : "Failed to save setting", "error");
      throw e;
    }
  };

  if (loading) return <div className="flex justify-center p-8"><Spinner /></div>;
  if (error) return <p className="text-destructive p-4">{error}</p>;

  return <SettingsForm schema={schema} values={values} onSave={handleSave} />;
}
