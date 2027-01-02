import { api } from "./client";

// OrgPolicy mirrors types.OrgPolicy. Value is the raw JSONB payload — a bool
// for allow_* keys, a number for max_* keys, a string for sys_prompt_org,
// or []string for allowed_models/providers.
export interface OrgPolicy {
  key: string;
  value: unknown;
  updatedAt: string;
}

export const policiesApi = {
  // GET /api/v1/orgs/:id/policies — returns all configured policies.
  listOrg: (orgId: string) => api.get<OrgPolicy[]>(`/orgs/${orgId}/policies`),

  // PUT /api/v1/orgs/:id/policies/:key — body is the raw JSON value
  // (e.g. true / 5 / "..." / [...]). The backend binds it as json.RawMessage.
  setOrg: (orgId: string, key: string, value: unknown) =>
    api.put<{ status: string }>(`/orgs/${orgId}/policies/${key}`, value),
};

// BedrockCandidateModels is the response for
// GET /orgs/:id/policies/bedrock-models (this task, 2026-12-23 — the
// write half of Bedrock configurability). `candidates` is the
// platform's real, CDK/IAM-derived invokable Bedrock model set — the
// same set a write to allowed_models is validated against for any
// Bedrock-shaped entry it contains. `allowedSubset` is undefined when
// the org has no allowed_models policy set at all (unrestricted —
// every candidate is currently usable); a present, possibly-empty
// array means the org has an explicit subset.
export interface BedrockCandidateModels {
  candidates: string[];
  allowedSubset?: string[];
  restricted: boolean;
}

export const bedrockPoliciesApi = {
  // GET /api/v1/orgs/:id/policies/bedrock-models
  candidateModels: (orgId: string) =>
    api.get<BedrockCandidateModels>(`/orgs/${orgId}/policies/bedrock-models`),
};
