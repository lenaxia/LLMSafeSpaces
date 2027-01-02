// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";
import { BEDROCK_MODEL_VENDORS, BEDROCK_REGION_PREFIXES, isBedrockModelIdLike } from "./bedrockModelId";

// UI-side mirror of pkg/secrets.IsBedrockModelID (same table). The
// OpenAI-on-Bedrock rows are the born-red cases: the previous
// split-by-dot, anthropic-only check routed global.openai.gpt-6.2-sol
// (four dot-separated parts) to the free-text textarea instead of the
// Bedrock checkbox picker.
describe("isBedrockModelIdLike", () => {
  const cases: Array<[string, boolean]> = [
    ["anthropic.claude-sonnet-5-5", true],
    ["us.anthropic.claude-sonnet-5-5", true],
    ["eu.anthropic.claude-opus-5-6", true],
    ["apac.anthropic.claude-haiku-5-5", true],
    ["global.anthropic.claude-fable-5-2", true],
    ["us-gov.anthropic.claude-sonnet-5-5", true],
    ["openai.gpt-6.2-sol", true],
    ["us.openai.gpt-6.2-sol", true],
    ["global.openai.gpt-6.2-sol", true],
    ["global.openai.gpt-6.3-astra", true],
    ["us.openai.gpt-6.3-astra", true],
    ["gpt-6.2-sol", false],
    ["gpt-4o", false],
    ["claude-sonnet-5-5", false],
    ["openai/gpt-6.2-sol", false],
    ["litellm/custom-model", false],
    ["openai_compatible.claude-5-5", false],
    ["acme.gpt-6.2-sol", false],
    ["global.acme.gpt-6.2-sol", false],
    ["mars.anthropic.claude-sonnet-5-5", false],
    ["global.global.anthropic.claude-sonnet-5-5", false],
    ["anthropic.", false],
    ["openai.", false],
    ["global.openai.", false],
    ["global.", false],
    ["", false],
  ];
  it.each(cases)("%s -> %s", (id, want) => {
    expect(isBedrockModelIdLike(id)).toBe(want);
  });

  it("uses the same explicit vendor/region sets as the backend", () => {
    expect([...BEDROCK_MODEL_VENDORS].sort()).toEqual(["anthropic", "openai"]);
    expect([...BEDROCK_REGION_PREFIXES].sort()).toEqual(
      ["apac", "au", "ca", "eu", "global", "in", "jp", "us", "us-gov"],
    );
  });
});
