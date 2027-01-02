// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// UI-side mirror of the backend's pkg/secrets.IsBedrockModelID
// (pkg/secrets/bedrock_model_id.go). It only decides which widget an
// already-stored allowed_models entry is shown in (Bedrock checkbox
// picker vs. free-text textarea); the backend stays the authority at
// write time. Keep both sets in sync with the Go constants — each is
// pinned by its own test.

/** Explicit Bedrock model-provider prefixes ("<vendor>.<model>"). */
export const BEDROCK_MODEL_VENDORS: readonly string[] = ["anthropic", "openai"];

/** Explicit cross-region inference-profile prefixes ("<region>.<vendor>.<model>"). */
export const BEDROCK_REGION_PREFIXES: readonly string[] = [
  "us",
  "us-gov",
  "eu",
  "apac",
  "au",
  "ca",
  "jp",
  "in",
  "global",
];

function hasBedrockVendorPrefix(s: string): boolean {
  for (const vendor of BEDROCK_MODEL_VENDORS) {
    if (s.startsWith(`${vendor}.`)) return s.length > vendor.length + 1;
  }
  return false;
}

/**
 * Reports whether id has a Bedrock model-ID shape. Prefix-based, never
 * a split-by-dot part count: the model segment may itself contain dots
 * ("gpt-6.2-sol").
 */
export function isBedrockModelIdLike(id: string): boolean {
  if (hasBedrockVendorPrefix(id)) return true;
  for (const region of BEDROCK_REGION_PREFIXES) {
    if (id.startsWith(`${region}.`)) return hasBedrockVendorPrefix(id.slice(region.length + 1));
  }
  return false;
}
