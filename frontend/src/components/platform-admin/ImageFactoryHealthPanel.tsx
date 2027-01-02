// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Platform-admin image-factory health panel (image-factory S5), read-only:
// the selected build provider, its readiness probe, the in-flight build
// count, and the most recent builds with their failure class and the
// provider's log link. The data comes from AdminGuard'd routes only.

import { useCallback, useEffect, useState, type ReactNode } from "react";
import {
  imageFactoryAdminApi,
  type ImageFactoryAdminBuild,
  type ImageFactoryHealth,
} from "../../api/imageFactoryAdmin";
import { Button } from "../ui/Button";
import { Spinner } from "../ui/Spinner";

const RECENT_BUILDS = 20;

function errMsg(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

// Only http(s) links are rendered as anchors (a provider-supplied URL is
// still untrusted input).
function safeHref(u?: string): string | undefined {
  if (!u) return undefined;
  try {
    const p = new URL(u);
    return p.protocol === "https:" || p.protocol === "http:" ? u : undefined;
  } catch {
    return undefined;
  }
}

export function ImageFactoryHealthPanel() {
  const [health, setHealth] = useState<ImageFactoryHealth | null>(null);
  const [builds, setBuilds] = useState<ImageFactoryAdminBuild[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async (refresh: boolean) => {
    setLoading(true);
    try {
      const [h, b] = await Promise.all([
        imageFactoryAdminApi.getHealth(refresh),
        imageFactoryAdminApi.listBuilds(RECENT_BUILDS),
      ]);
      setHealth(h);
      setBuilds(b);
      setError(null);
    } catch (e) {
      setError(errMsg(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load(false);
  }, [load]);

  return (
    <section aria-label="Image factory health" className="space-y-3 rounded-md border border-border p-4">
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-semibold text-muted-foreground uppercase tracking-wide">Build Provider</h3>
        <Button variant="outline" size="sm" onClick={() => void load(true)} disabled={loading}>
          Re-check
        </Button>
      </div>

      {loading && !health && <Spinner size="sm" />}
      {error && <p className="text-sm text-red-500" role="alert">{error}</p>}

      {health && (
        <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-sm">
          <dt className="text-muted-foreground">Provider</dt>
          <dd data-testid="if-provider">
            {health.provider || "builds disabled"}
            {health.provider && !health.explicit && <span className="text-muted-foreground"> (legacy config)</span>}
          </dd>
          <dt className="text-muted-foreground">Probe</dt>
          <dd data-testid="if-probe">
            {health.probe.ok ? (
              <span className="text-green-600">ok</span>
            ) : (
              <span className="text-red-500">failed: {health.probe.error || "unknown error"}</span>
            )}
            {health.probe.checkedAt && (
              <span className="text-muted-foreground"> · checked {new Date(health.probe.checkedAt).toLocaleString()}</span>
            )}
          </dd>
          <dt className="text-muted-foreground">In flight</dt>
          <dd data-testid="if-inflight">{health.inFlight}</dd>
        </dl>
      )}

      {health && (
        <div>
          <h4 className="mb-2 text-xs font-semibold text-muted-foreground uppercase tracking-wide">Recent builds</h4>
          {builds.length === 0 ? (
            <p className="text-sm text-muted-foreground">No builds yet.</p>
          ) : (
            <table className="w-full text-left text-xs">
              <thead className="text-muted-foreground">
                <tr>
                  <th className="py-1 pr-2">Started</th>
                  <th className="py-1 pr-2">Hash</th>
                  <th className="py-1 pr-2">Provider</th>
                  <th className="py-1 pr-2">Status</th>
                  <th className="py-1 pr-2">Failure class</th>
                  <th className="py-1">Logs</th>
                </tr>
              </thead>
              <tbody>
                {builds.map((b) => {
                  const href = safeHref(b.logsUrl);
                  return (
                    <tr key={b.id} className="border-t border-border" title={b.failureReason || undefined}>
                      <td className="py-1 pr-2">{new Date(b.startedAt).toLocaleString()}</td>
                      <td className="py-1 pr-2 font-mono">{b.hash}-{b.baseVersion}</td>
                      <td className="py-1 pr-2">{b.provider}</td>
                      <td className="py-1 pr-2">{b.status}{b.verifyPendingSince ? " (verifying)" : ""}</td>
                      <td className="py-1 pr-2">{b.failureClass ?? ""}</td>
                      <td className="py-1">
                        {href ? (
                          <a href={href} target="_blank" rel="noopener noreferrer" className="text-accent hover:underline">
                            logs
                          </a>
                        ) : (
                          ""
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </div>
      )}
    </section>
  );
}

/** The platform-admin Image Factory page: health panel + the catalog/configs tab. */
export function PlatformImageFactoryPage({ children }: { children: ReactNode }) {
  return (
    <div className="space-y-6">
      <ImageFactoryHealthPanel />
      {children}
    </div>
  );
}
