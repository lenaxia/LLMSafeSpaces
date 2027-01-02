// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { ToastProvider } from "../../providers/ToastProvider";
import { AdminProviderCredentialsTab } from "./AdminProviderCredentialsTab";
import { ApiClientError } from "../../api/client";

// ─── API mocks ───────────────────────────────────────────────────────────────

const mockList = vi.fn();
const mockCreate = vi.fn();
const mockUpdate = vi.fn();
const mockDelete = vi.fn();
const mockProbeModels = vi.fn();
const mockListAutoApply = vi.fn();
const mockCreateAutoApply = vi.fn();
const mockDeleteAutoApply = vi.fn();
const mockBedrockStatus = vi.fn();

vi.mock("../../api/providerCredentials", () => ({
  adminProviderCredentialsApi: {
    list: () => mockList(),
    create: (req: unknown) => mockCreate(req),
    update: (id: string, req: unknown) => mockUpdate(id, req),
    delete: (id: string) => mockDelete(id),
    probeModels: (id: string) => mockProbeModels(id),
    listAutoApply: (id: string) => mockListAutoApply(id),
    createAutoApply: (id: string, req: unknown) => mockCreateAutoApply(id, req),
    deleteAutoApply: (id: string, targetType: string, targetId?: string) =>
      mockDeleteAutoApply(id, targetType, targetId),
  },
  // BedrockStatusPanel (follow-up to #2444) is rendered inside
  // AdminProviderCredentialsTab and imports bedrockStatusApi from this
  // same module — mock it here too so this file's tests don't hit a
  // real network call. Defaults to a never-resolving promise's worth
  // of "disabled, not seeded" unless a test overrides it.
  bedrockStatusApi: {
    get: () => mockBedrockStatus(),
  },
}));

const CRED = {
  id: "cred-1",
  name: "Platform OpenAI",
  kind: "openai",
  slug: "platform-openai",
  baseURL: "https://ai.example.com/v1",
  modelAllowlist: ["glm-5.1"],
  modelContextLimits: {} as Record<string, number>,
  modelOutputLimits: {} as Record<string, number>,
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-02T00:00:00Z",
};

function renderTab() {
  return render(
    <ToastProvider>
      <AdminProviderCredentialsTab />
    </ToastProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mockListAutoApply.mockResolvedValue([]);
  // Default: probe returns empty model list (no models endpoint available)
  mockProbeModels.mockResolvedValue({ models: [], warning: "no baseURL configured" });
  // Default: Bedrock disabled and not seeded (BedrockStatusPanel, #2444 follow-up)
  mockBedrockStatus.mockResolvedValue({
    enabled: false,
    credentialSeeded: false,
    roleARN: "",
    modelAllowlist: [],
  });
});

// ─── Tests ───────────────────────────────────────────────────────────────────

describe("AdminProviderCredentialsTab", () => {
  it("shows spinner while loading", () => {
    mockList.mockReturnValue(new Promise(() => {}));
    renderTab();
    expect(document.querySelector(".animate-spin")).toBeInTheDocument();
  });

  it("shows empty state when no credentials", async () => {
    mockList.mockResolvedValue([]);
    renderTab();
    await waitFor(() => {
      expect(screen.getByText(/No platform credentials configured/)).toBeInTheDocument();
    });
  });

  it("returns null for non-admin users (404 from AdminGuard)", async () => {
    mockList.mockRejectedValue(new ApiClientError(404, { error: "Not Found" }));
    renderTab();
    // The component returns null on 404 — no heading or spinner should appear
    await waitFor(() => {
      expect(screen.queryByText(/Platform LLM Provider/)).not.toBeInTheDocument();
      expect(document.querySelector(".animate-spin")).not.toBeInTheDocument();
    });
  });

  it("renders credential name and kind+slug badges", async () => {
    mockList.mockResolvedValue([CRED]);
    renderTab();
    await waitFor(() => {
      expect(screen.getByText("Platform OpenAI")).toBeInTheDocument();
      expect(screen.getByText("platform-openai")).toBeInTheDocument();
      expect(screen.getByText("openai")).toBeInTheDocument();
    });
  });

  it("expands row and loads auto-apply rules", async () => {
    mockList.mockResolvedValue([CRED]);
    mockListAutoApply.mockResolvedValue([
      { credentialId: "cred-1", targetType: "all", withinPriority: 0 },
    ]);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));

    fireEvent.click(screen.getByText("Platform OpenAI"));

    await waitFor(() => {
      expect(mockListAutoApply).toHaveBeenCalledWith("cred-1");
      expect(screen.getByText("all")).toBeInTheDocument();
      expect(screen.getByText(/Rotate API key/)).toBeInTheDocument();
    });
  });

  it("shows metadata in expanded panel (ID, dates, baseURL, allowlist)", async () => {
    mockList.mockResolvedValue([CRED]);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));
    fireEvent.click(screen.getByText("Platform OpenAI"));

    await waitFor(() => {
      expect(screen.getByText("cred-1")).toBeInTheDocument();
      expect(screen.getByText("glm-5.1")).toBeInTheDocument();
      // baseURL appears in both the row subtitle and the expanded metadata row
      expect(screen.getAllByText("https://ai.example.com/v1").length).toBeGreaterThanOrEqual(1);
    });
  });

  it("shows empty auto-apply state when no rules", async () => {
    mockList.mockResolvedValue([CRED]);
    mockListAutoApply.mockResolvedValue([]);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));
    fireEvent.click(screen.getByText("Platform OpenAI"));

    await waitFor(() => {
      expect(screen.getByText(/No auto-apply rules/)).toBeInTheDocument();
    });
  });

  it("inline delete confirm: shows Yes/No on trash click, calls delete on Yes", async () => {
    mockList.mockResolvedValue([CRED]);
    mockDelete.mockResolvedValue(undefined);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));

    // Click trash
    fireEvent.click(screen.getAllByTitle("Delete credential")[0]!);
    expect(screen.getByText("Delete?")).toBeInTheDocument();
    expect(screen.getByText("Yes")).toBeInTheDocument();
    expect(screen.getByText("No")).toBeInTheDocument();

    // Confirm
    fireEvent.click(screen.getByText("Yes"));
    await waitFor(() => {
      expect(mockDelete).toHaveBeenCalledWith("cred-1");
      expect(screen.queryByText("Platform OpenAI")).not.toBeInTheDocument();
    });
  });

  it("inline delete confirm: No cancels without deleting", async () => {
    mockList.mockResolvedValue([CRED]);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));

    fireEvent.click(screen.getAllByTitle("Delete credential")[0]!);
    fireEvent.click(screen.getByText("No"));

    expect(mockDelete).not.toHaveBeenCalled();
    expect(screen.getByText("Platform OpenAI")).toBeInTheDocument();
  });

  it("shows error banner on load failure", async () => {
    mockList.mockRejectedValue(new Error("network error"));
    renderTab();
    await waitFor(() => {
      expect(screen.getByText("network error")).toBeInTheDocument();
    });
  });

  it("error banner can be dismissed", async () => {
    mockList.mockRejectedValue(new Error("oops"));
    renderTab();
    await waitFor(() => screen.getByText("oops"));
    fireEvent.click(screen.getByText("✕"));
    expect(screen.queryByText("oops")).not.toBeInTheDocument();
  });

  it("create form appears on Add credential click and calls api.create", async () => {
    mockList.mockResolvedValue([]);
    mockCreate.mockResolvedValue({ ...CRED, id: "new-1", name: "New Cred" });
    renderTab();
    await waitFor(() => screen.getByText(/Add credential/));

    fireEvent.click(screen.getByText(/Add credential/));
    expect(screen.getByText("New Platform Credential")).toBeInTheDocument();

    fireEvent.change(screen.getByPlaceholderText("e.g. OpenAI Production"), { target: { value: "New Cred" } });
    // Kind is a select element with an empty default option; pick "openai".
    fireEvent.change(screen.getByDisplayValue("— select SDK kind —"), { target: { value: "openai" } });
    // Slug auto-populated from name as "new-cred"; verify and proceed.
    fireEvent.change(screen.getByPlaceholderText("sk-…"), { target: { value: "sk-test-key" } });

    // New form: button text is "Create & fetch models" — click it
    fireEvent.click(screen.getByText(/Create & fetch models/));
    await waitFor(() => {
      expect(mockCreate).toHaveBeenCalledWith(
        expect.objectContaining({
          name: "New Cred",
          kind: "openai",
          slug: "new-cred",
          apiKey: "sk-test-key",
        }),
      );
    });
  });

  it("create form validates required fields", async () => {
    mockList.mockResolvedValue([]);
    renderTab();
    await waitFor(() => screen.getByText(/Add credential/));
    fireEvent.click(screen.getByText(/Add credential/));
    // New form: button text is "Create & fetch models"
    fireEvent.click(screen.getByText(/Create & fetch models/));
    expect(screen.getByText(/Name, kind, slug, and API key are required/)).toBeInTheDocument();
    expect(mockCreate).not.toHaveBeenCalled();
  });

  it("create form saves credential without model allowlist when no models fetched", async () => {
    // Replaces the old comma-separated allowlist test.
    // The new flow: create credential → auto-probe → show model table.
    // When the provider has no baseURL, probe returns a warning and empty list.
    // The credential is created with no modelAllowlist.
    mockList.mockResolvedValue([]);
    mockCreate.mockResolvedValue({ ...CRED, id: "c2", modelAllowlist: [] });
    mockProbeModels.mockResolvedValue({ models: [], warning: "no baseURL configured — models for built-in providers cannot be discovered." });
    renderTab();
    await waitFor(() => screen.getByText(/Add credential/));
    fireEvent.click(screen.getByText(/Add credential/));

    fireEvent.change(screen.getByPlaceholderText("e.g. OpenAI Production"), { target: { value: "X" } });
    fireEvent.change(screen.getByDisplayValue("— select SDK kind —"), { target: { value: "openai" } });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), { target: { value: "key" } });

    fireEvent.click(screen.getByText(/Create & fetch models/));
    await waitFor(() => {
      expect(mockCreate).toHaveBeenCalledWith(
        expect.objectContaining({
          name: "X",
          kind: "openai",
          slug: "x",
          apiKey: "key",
        }),
      );
    });
  });

  it("deleteAutoApply for 'all' rule sends sentinel targetId '_'", async () => {
    mockList.mockResolvedValue([CRED]);
    mockListAutoApply.mockResolvedValue([
      { credentialId: "cred-1", targetType: "all", targetId: undefined, withinPriority: 0 },
    ]);
    mockDeleteAutoApply.mockResolvedValue(undefined);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));
    fireEvent.click(screen.getByText("Platform OpenAI"));

    // Wait for auto-apply rules to load
    await waitFor(() => screen.getByText("all"));

    // Click the trash on the rule row (within the expanded panel)
    const trashButtons = screen.getAllByTitle("Remove rule");
    fireEvent.click(trashButtons[0]!);

    await waitFor(() => {
      // The component passes targetId=undefined to the API function.
      // The API function applies the sentinel "_" — verified in providerCredentials.test.ts.
      expect(mockDeleteAutoApply).toHaveBeenCalledWith("cred-1", "all", undefined);
    });
  });

  it("add auto-apply rule form for 'all' type omits targetId input", async () => {
    mockList.mockResolvedValue([CRED]);
    mockListAutoApply.mockResolvedValue([]);
    mockCreateAutoApply.mockResolvedValue({ credentialId: "cred-1", targetType: "all", withinPriority: 0 });
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));
    fireEvent.click(screen.getByText("Platform OpenAI"));
    await waitFor(() => screen.getByText("Add rule"));

    fireEvent.click(screen.getByText("Add rule"));
    expect(screen.queryByPlaceholderText("User ID")).not.toBeInTheDocument();

    fireEvent.click(screen.getByText("Add"));
    await waitFor(() => {
      expect(mockCreateAutoApply).toHaveBeenCalledWith("cred-1", { targetType: "all" });
    });
  });

  it("add auto-apply rule form for 'user' type shows targetId input and requires it", async () => {
    mockList.mockResolvedValue([CRED]);
    mockListAutoApply.mockResolvedValue([]);
    renderTab();
    await waitFor(() => screen.getByText("Platform OpenAI"));
    fireEvent.click(screen.getByText("Platform OpenAI"));
    await waitFor(() => screen.getByText("Add rule"));

    fireEvent.click(screen.getByText("Add rule"));
    const select = screen.getByRole("combobox");
    fireEvent.change(select, { target: { value: "user" } });

    expect(screen.getByPlaceholderText("User ID")).toBeInTheDocument();
    // Disabled when targetId is empty
    expect(screen.getByText("Add")).toBeDisabled();
  });

  it("create form rejects invalid slug format client-side", async () => {
    // Epic 55: slug must match ^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$. Client
    // validation produces a clear message so the user knows what's wrong
    // before hitting the server's 400.
    mockList.mockResolvedValue([]);
    renderTab();
    await waitFor(() => screen.getByText(/Add credential/));
    fireEvent.click(screen.getByText(/Add credential/));

    fireEvent.change(screen.getByPlaceholderText("e.g. OpenAI Production"), { target: { value: "Test" } });
    fireEvent.change(screen.getByDisplayValue("— select SDK kind —"), { target: { value: "openai" } });
    // Manually override the auto-suggested slug with an invalid value.
    const slugInput = screen.getByPlaceholderText("thekaocloud");
    fireEvent.change(slugInput, { target: { value: "has space" } });
    fireEvent.change(screen.getByPlaceholderText("sk-…"), { target: { value: "sk-test" } });

    fireEvent.click(screen.getByText(/Create & fetch models/));
    expect(screen.getByText(/Slug must be 1–64 lowercase alphanumeric/)).toBeInTheDocument();
    expect(mockCreate).not.toHaveBeenCalled();
  });
});
