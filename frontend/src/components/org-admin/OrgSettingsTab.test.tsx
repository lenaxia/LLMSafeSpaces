import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { describe, it, expect, vi, beforeEach } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { ToastProvider } from "../../providers/ToastProvider";
import { OrgAdminSettingsTab } from "./OrgSettingsTab";
import type { OrgResponse } from "../../api/orgs";

const mockListOrgPolicies = vi.fn();
const mockSetOrgPolicy = vi.fn();
const mockOutletContext = vi.fn();
const mockBedrockCandidateModels = vi.fn();

vi.mock("../../api/policies", () => ({
  policiesApi: {
    listOrg: (id: string) => mockListOrgPolicies(id),
    setOrg: (id: string, key: string, value: unknown) => mockSetOrgPolicy(id, key, value),
  },
  bedrockPoliciesApi: {
    candidateModels: (id: string) => mockBedrockCandidateModels(id),
  },
}));

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>("react-router-dom");
  return { ...actual, useOutletContext: () => mockOutletContext() };
});

const ORG: OrgResponse = {
  id: "org-1",
  name: "Acme",
  slug: "acme",
  createdBy: "u-1",
  createdAt: "2026-01-01T00:00:00Z",
  updatedAt: "2026-01-01T00:00:00Z",
  status: "active",
  planId: "team",
  subscriptionStatus: "active",
  userRole: "admin",
  memberCount: 2,
};

function renderTab() {
  mockOutletContext.mockReturnValue({ org: ORG, isAdmin: true });
  return render(
    <ToastProvider>
      <MemoryRouter>
        <OrgAdminSettingsTab />
      </MemoryRouter>
    </ToastProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mockListOrgPolicies.mockResolvedValue([]);
  mockSetOrgPolicy.mockResolvedValue(undefined);
  mockBedrockCandidateModels.mockResolvedValue({ candidates: [], restricted: false });
});

describe("OrgAdminSettingsTab", () => {
  it("renders the three policy cards", async () => {
    renderTab();
    await waitFor(() => expect(screen.getByText("Workspace Limits")).toBeInTheDocument());
    expect(screen.getByText("Model & Provider Restrictions")).toBeInTheDocument();
    expect(screen.getByText("MCP & Image Defaults")).toBeInTheDocument();
  });

  it("loads existing policy values on mount", async () => {
    mockListOrgPolicies.mockResolvedValue([
      { key: "max_workspaces_per_member", value: 10, updatedAt: "2026-01-01T00:00:00Z" },
      { key: "max_active_workspaces_per_member", value: 5, updatedAt: "2026-01-01T00:00:00Z" },
      { key: "allowed_models", value: ["gpt-4o", "claude-sonnet-4"], updatedAt: "2026-01-01T00:00:00Z" },
      { key: "allowed_providers", value: ["openai"], updatedAt: "2026-01-01T00:00:00Z" },
      { key: "max_mcp_servers_per_workspace", value: 3, updatedAt: "2026-01-01T00:00:00Z" },
      { key: "default_runtime", value: "python-3.12", updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    await waitFor(() => expect(screen.getByDisplayValue("10")).toBeInTheDocument());
    expect(screen.getByDisplayValue("5")).toBeInTheDocument();
    expect(screen.getByDisplayValue("3")).toBeInTheDocument();
    expect(screen.getByDisplayValue("python-3.12")).toBeInTheDocument();
    // Model restriction toggle is ON because allowed_models is non-empty
    expect(screen.getByText("Only listed models are available to members")).toBeInTheDocument();
    // Provider restriction toggle is ON
    expect(screen.getByText("Only listed providers are available to members")).toBeInTheDocument();
  });

  it("saves workspace limits when Save Limits is clicked", async () => {
    renderTab();
    await waitFor(() => expect(screen.getByText("Save Limits")).toBeInTheDocument());

    // Find the max-workspaces input by its nearby label text
    const maxLabel = screen.getByText("Max workspaces per member");
    const container = maxLabel.closest("div")?.parentElement;
    const wsInput = container?.querySelector('input[type="number"]') as HTMLInputElement;
    fireEvent.change(wsInput, { target: { value: "15" } });

    fireEvent.click(screen.getByText("Save Limits"));

    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "max_workspaces_per_member", 15),
    );
  });

  it("saves model restrictions as an array when restrict is enabled", async () => {
    renderTab();
    await waitFor(() => expect(screen.getByText("Restrict allowed models")).toBeInTheDocument());

    // Enable restriction toggle
    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[0]!); // first switch = restrict models

    // Type model names
    await waitFor(() => expect(screen.getByPlaceholderText(/gpt-4o/)).toBeInTheDocument());
    fireEvent.change(screen.getByPlaceholderText(/gpt-4o/), {
      target: { value: "gpt-4o\nclaude-sonnet-4" },
    });

    fireEvent.click(screen.getByText("Save Models"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_models", ["gpt-4o", "claude-sonnet-4"]),
    );
  });

  it("merges the Bedrock checkbox subset with the free-text models into one allowed_models write", async () => {
    // This task, 2026-12-23: the free-text textarea and the Bedrock
    // picker both feed the same allowed_models policy.
    mockBedrockCandidateModels.mockResolvedValue({
      candidates: ["us.anthropic.claude-sonnet-5-5"],
      restricted: false,
    });
    renderTab();
    await waitFor(() => expect(screen.getByText("Restrict allowed models")).toBeInTheDocument());

    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[0]!); // restrict models on

    await waitFor(() => expect(screen.getByPlaceholderText(/gpt-4o/)).toBeInTheDocument());
    fireEvent.change(screen.getByPlaceholderText(/gpt-4o/), { target: { value: "gpt-4o" } });

    await waitFor(() => expect(screen.getByLabelText("us.anthropic.claude-sonnet-5-5")).toBeInTheDocument());
    fireEvent.click(screen.getByLabelText("us.anthropic.claude-sonnet-5-5"));

    fireEvent.click(screen.getByText("Save Models"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_models", [
        "gpt-4o",
        "us.anthropic.claude-sonnet-5-5",
      ]),
    );
  });

  it("saves empty array when model restriction is disabled", async () => {
    // Start with models restricted
    mockListOrgPolicies.mockResolvedValue([
      { key: "allowed_models", value: ["gpt-4o"], updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    await waitFor(() => expect(screen.getByText("Only listed models are available to members")).toBeInTheDocument());

    // Disable restriction toggle
    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[0]!); // toggle off

    fireEvent.click(screen.getByText("Save Models"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_models", []),
    );
  });

  it("saves MCP cap and default runtime together", async () => {
    renderTab();
    await waitFor(() => expect(screen.getByText("Save Settings")).toBeInTheDocument());

    // The MCP cap is the last number input (spinbutton)
    const inputs = screen.getAllByRole("spinbutton");
    fireEvent.change(inputs[inputs.length - 1]!, { target: { value: "5" } });

    // Change default runtime
    const runtimeInput = screen.getByLabelText("Default workspace image");
    fireEvent.change(runtimeInput, { target: { value: "my-image" } });

    fireEvent.click(screen.getByText("Save Settings"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "max_mcp_servers_per_workspace", 5),
    );
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "default_runtime", "my-image"),
    );
  });

  it("shows error toast on save failure", async () => {
    mockSetOrgPolicy.mockRejectedValue(new Error("feature gate rejected"));
    renderTab();
    await waitFor(() => expect(screen.getByText("Save Settings")).toBeInTheDocument());

    fireEvent.click(screen.getByText("Save Settings"));
    await waitFor(() => expect(screen.getByText("Failed to save")).toBeInTheDocument());
  });

  it("saves provider restrictions as an array when restrict is enabled", async () => {
    renderTab();
    await waitFor(() => expect(screen.getByText("Restrict allowed providers")).toBeInTheDocument());

    // Enable provider restriction toggle (second switch)
    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[1]!);

    // Type provider names
    await waitFor(() => expect(screen.getByPlaceholderText(/openai/)).toBeInTheDocument());
    fireEvent.change(screen.getByPlaceholderText(/openai/), {
      target: { value: "openai\nanthropic" },
    });

    fireEvent.click(screen.getByText("Save Providers"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_providers", ["openai", "anthropic"]),
    );
  });

  it("saves empty array when provider restriction is disabled", async () => {
    // Start with providers restricted
    mockListOrgPolicies.mockResolvedValue([
      { key: "allowed_providers", value: ["openai"], updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    await waitFor(() => expect(screen.getByText("Only listed providers are available to members")).toBeInTheDocument());

    // Disable restriction toggle (second switch)
    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[1]!);

    fireEvent.click(screen.getByText("Save Providers"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_providers", []),
    );
  });

  it("renders and saves image restriction policy", async () => {
    mockListOrgPolicies.mockResolvedValue([
      { key: "allowed_image_configs", value: ["s-abc", "s-def"], updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    await waitFor(() =>
      expect(screen.getByText("Only listed image hashes are launchable by members")).toBeInTheDocument(),
    );
    fireEvent.click(screen.getByText("Save Image Restrictions"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_image_configs", ["s-abc", "s-def"]),
    );
  });

  it("shows unrestricted caption when image restriction is absent", async () => {
    mockListOrgPolicies.mockResolvedValue([]);
    renderTab();
    await waitFor(() =>
      expect(screen.getByText("All visible images are launchable (unrestricted)")).toBeInTheDocument(),
    );
  });

  it("saves empty array when image restriction is disabled", async () => {
    mockListOrgPolicies.mockResolvedValue([
      { key: "allowed_image_configs", value: ["s-abc"], updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    await waitFor(() =>
      expect(screen.getByText("Only listed image hashes are launchable by members")).toBeInTheDocument(),
    );
    // The image restriction toggle is the third switch (after models + providers)
    const switches = screen.getAllByRole("switch");
    fireEvent.click(switches[2]!);
    fireEvent.click(screen.getByText("Save Image Restrictions"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "allowed_image_configs", []),
    );
  });

  // F18: the MCP cap's effective default when unset is 5 (the backend's
  // DefaultMaxMcpServersPerWorkspace) — the form must show it rather than a
  // 0 that a save would then persist.
  it("shows the effective MCP default 5 when the cap is unset, and saves it unchanged", async () => {
    mockListOrgPolicies.mockResolvedValue([]);
    renderTab();
    const mcp = (await screen.findByLabelText("Max MCP servers per workspace")) as HTMLInputElement;
    expect(mcp.value).toBe("5");
    expect(screen.getByText(/default 5/)).toBeInTheDocument();

    fireEvent.click(screen.getByText("Save Settings"));
    await waitFor(() =>
      expect(mockSetOrgPolicy).toHaveBeenCalledWith("org-1", "max_mcp_servers_per_workspace", 5),
    );
  });

  it("round-trips a stored MCP cap of 0 as unlimited", async () => {
    mockListOrgPolicies.mockResolvedValue([
      { key: "max_mcp_servers_per_workspace", value: 0, updatedAt: "2026-01-01T00:00:00Z" },
    ]);
    renderTab();
    const mcp = (await screen.findByLabelText("Max MCP servers per workspace")) as HTMLInputElement;
    expect(mcp.value).toBe("0");
    expect(screen.getByText(/single workspace \(0 = unlimited/)).toBeInTheDocument();
  });

  it("unset workspace limits display 0, which the backend now reads as unlimited", async () => {
    mockListOrgPolicies.mockResolvedValue([]);
    renderTab();
    const ws = (await screen.findByLabelText("Max workspaces per member")) as HTMLInputElement;
    const active = screen.getByLabelText("Max active workspaces per member") as HTMLInputElement;
    expect(ws.value).toBe("0");
    expect(active.value).toBe("0");
  });

  it("describes the default image as a config hash (names never resolve)", async () => {
    renderTab();
    const input = (await screen.findByLabelText("Default workspace image")) as HTMLInputElement;
    expect(input.placeholder).toMatch(/^e\.g\. s-/);
    expect(screen.queryByText(/name or hash/)).not.toBeInTheDocument();
  });
});
