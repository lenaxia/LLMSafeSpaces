// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Bedrock-via-IRSA org model subset picker (this task, 2026-12-23 —
// the write half of "configurable via UX/API/MCP/SDK", follow-up to
// #2465's read-only status panel). Renders checkboxes against the
// platform's real, CDK/IAM-derived invokable Bedrock model set
// (GET /orgs/:id/policies/bedrock-models) rather than making the org
// admin type Bedrock model ID strings into the generic free-text
// "Restrict allowed models" textarea in OrgAdminSettingsTab — that
// textarea still exists and still works for non-Bedrock models; this
// is additive, matching the backend's additive validation on the same
// allowed_models write path (api/internal/handlers/policies.go's
// rejectedBedrockModelIDs). An org can only narrow within the real
// candidate set, never widen beyond it — a candidate that is unchecked
// is simply left out of the write; there is nothing to "add" here that
// IAM doesn't already allow.

import { useEffect, useState } from "react";
import { bedrockPoliciesApi } from "../../api/policies";
import { Spinner } from "../ui";

export function BedrockModelPicker({
  orgId,
  selected,
  onChange,
}: {
  orgId: string;
  /** Currently-checked Bedrock model IDs, kept in the parent's broader
   * allowed_models list alongside any non-Bedrock entries. */
  selected: string[];
  onChange: (next: string[]) => void;
}) {
  const [candidates, setCandidates] = useState<string[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    bedrockPoliciesApi
      .candidateModels(orgId)
      .then((resp) => {
        if (!cancelled) setCandidates(resp.candidates);
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(e instanceof Error ? e.message : "Failed to load Bedrock models");
      });
    return () => {
      cancelled = true;
    };
  }, [orgId]);

  if (error) {
    // Stay quiet rather than block the surrounding free-text model
    // restriction UI, which works fine without this picker (same
    // posture BedrockStatusPanel takes for a deployment where Bedrock
    // isn't wired).
    return null;
  }

  if (candidates === null) {
    return (
      <div className="flex items-center gap-2 py-2 text-xs text-muted-foreground">
        <Spinner className="h-3 w-3" /> Loading Bedrock models…
      </div>
    );
  }

  if (candidates.length === 0) {
    return null;
  }

  const toggle = (id: string, checked: boolean) => {
    if (checked) {
      if (!selected.includes(id)) onChange([...selected, id]);
    } else {
      onChange(selected.filter((s) => s !== id));
    }
  };

  return (
    <div className="space-y-1.5 rounded-md border border-border/50 bg-muted/10 p-3">
      <p className="text-xs font-medium text-muted-foreground">
        AWS Bedrock (IRSA) models
      </p>
      <p className="text-[11px] text-muted-foreground">
        The platform's real, IAM-enforced invokable set. Check which ones this org's members may use — you can narrow this set, but never widen it beyond what's listed here.
      </p>
      <ul className="space-y-1 pt-1">
        {candidates.map((id) => (
          <li key={id} className="flex items-center gap-2">
            <input
              type="checkbox"
              id={`bedrock-model-${id}`}
              checked={selected.includes(id)}
              onChange={(e) => toggle(id, e.target.checked)}
              className="h-3.5 w-3.5"
            />
            <label htmlFor={`bedrock-model-${id}`} className="font-mono text-xs">
              {id}
            </label>
          </li>
        ))}
      </ul>
    </div>
  );
}
